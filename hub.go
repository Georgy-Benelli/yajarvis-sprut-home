package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type dict = map[string]any
type config struct {
	Host    string
	Token   string
	VoskURL string `json:"vosk_url"`
	Aliases string
}
type session struct {
	ws     *websocket.Conn
	id     int
	serial string
}

var errConfig = errors.New("Укажите IP и локальный пароль Sprut.hub в карточке плагина.")

func endpoint(host string) (string, error) {
	u, e := url.Parse("ws://" + strings.TrimSpace(host))
	if e != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errConfig
	}
	ip, e := netip.ParseAddr(u.Hostname())
	if e != nil || (!ip.IsPrivate() && !ip.IsLoopback()) {
		return "", errConfig
	}
	port := u.Port()
	if port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return "", errConfig
		}
		u.Host = net.JoinHostPort(ip.String(), port)
	}
	u.Path = "/spruthub"
	return u.String(), nil
}
func connect(ctx context.Context, c config) (*session, error) {
	addr, e := endpoint(c.Host)
	if e != nil || c.Token == "" {
		return nil, errConfig
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ws, _, e := websocket.Dial(ctx, addr, &websocket.DialOptions{HTTPClient: client, HTTPHeader: http.Header{"Origin": []string{"http://spruthub.local"}}, Subprotocols: []string{"json-rpc"}})
	if e != nil {
		return nil, errors.New("Sprut.hub не ответил по локальной сети.")
	}
	ws.SetReadLimit(20 << 20)
	s := &session{ws: ws}
	var hubs struct{ Hubs []struct{ Serial string } }
	if e = s.call(ctx, c, "hub", "list", dict{}, &hubs); e != nil {
		ws.CloseNow()
		return nil, e
	}
	if len(hubs.Hubs) != 1 || hubs.Hubs[0].Serial == "" {
		ws.CloseNow()
		return nil, errors.New("По этому адресу не удалось однозначно определить хаб.")
	}
	s.serial = hubs.Hubs[0].Serial
	return s, nil
}
func (s *session) call(ctx context.Context, c config, group, op string, args dict, dest any) error {
	s.id++
	m := dict{"id": s.id, "token": c.Token, "params": dict{group: dict{op: args}}}
	if s.serial != "" {
		m["serial"] = s.serial
	}
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	if e = s.ws.Write(ctx, websocket.MessageText, b); e != nil {
		return errors.New("Не удалось передать запрос хабу.")
	}
	for {
		_, raw, e := s.ws.Read(ctx)
		if e != nil {
			return errors.New("Нет подтверждения от Sprut.hub.")
		}
		var r struct {
			ID     int
			Error  json.RawMessage
			Result json.RawMessage
		}
		if e = json.Unmarshal(raw, &r); e != nil {
			return errors.New("Некорректный ответ хаба.")
		}
		if r.ID != s.id {
			continue
		}
		if len(r.Error) > 0 && string(r.Error) != "null" {
			return errors.New("Sprut.hub отклонил запрос. Проверьте локальный пароль и права.")
		}
		if len(r.Result) == 0 || string(r.Result) == "null" {
			return errors.New("Нет результата от хаба.")
		}
		if dest == nil {
			return nil
		}
		var wrapper map[string]map[string]json.RawMessage
		if json.Unmarshal(r.Result, &wrapper) == nil {
			if v := wrapper[group][op]; len(v) > 0 {
				r.Result = v
			}
		}
		if e = json.Unmarshal(r.Result, dest); e != nil {
			return errors.New("Не удалось прочитать данные хаба.")
		}
		return nil
	}
}

type device struct {
	ID       int
	Name     string
	RoomID   int
	Room     json.RawMessage
	Services []struct {
		SID             int
		Type, Name      string
		Characteristics []struct {
			CID     int
			Control struct {
				Type, Name string
				Write      bool
				Value      map[string]json.RawMessage
			}
		}
	}
}
type point struct {
	Key, Device, Room, Service, ServiceName, Name string
	Writable                                      bool
	Value                                         any
	kind                                          string
	a, s, c                                       int
}

func points(devs []device, rooms map[int]string) []point {
	var all []point
	for _, d := range devs {
		rid := d.RoomID
		if rid == 0 {
			_ = json.Unmarshal(d.Room, &rid)
		}
		for _, s := range d.Services {
			if s.Type == "AccessoryInformation" {
				continue
			}
			for _, ch := range s.Characteristics {
				ct := ch.Control
				name := ct.Type
				if name == "" {
					name = ct.Name
				}
				if name == "" || d.ID <= 0 || s.SID <= 0 || ch.CID <= 0 {
					continue
				}
				p := point{Key: fmt.Sprintf("%d/%d/%d", d.ID, s.SID, ch.CID), Device: d.Name, Room: rooms[rid], Service: s.Type, ServiceName: s.Name, Name: name, Writable: ct.Write, a: d.ID, s: s.SID, c: ch.CID}
				for _, kind := range []string{"boolValue", "intValue", "longValue", "doubleValue", "stringValue"} {
					if b := ct.Value[kind]; len(b) > 0 {
						p.kind = kind
						_ = json.Unmarshal(b, &p.Value)
						break
					}
				}
				all = append(all, p)
			}
		}
	}
	return all
}
func (s *session) catalog(ctx context.Context, c config) ([]point, error) {
	var r struct {
		Rooms []struct {
			ID   int
			Name string
		}
	}
	if e := s.call(ctx, c, "room", "list", dict{}, &r); e != nil {
		return nil, e
	}
	rooms := map[int]string{}
	for _, v := range r.Rooms {
		rooms[v.ID] = v.Name
	}
	var a struct{ Accessories []device }
	if e := s.call(ctx, c, "accessory", "list", dict{"expand": "services,characteristics"}, &a); e != nil {
		return nil, e
	}
	return points(a.Accessories, rooms), nil
}
func (p point) light() bool {
	return (p.Service == "Lightbulb" || p.Service == "Switch" || p.Service == "Outlet") && p.Name == "On" && p.Writable && p.kind == "boolValue"
}
func (s *session) set(ctx context.Context, c config, p point, value any) error {
	if !p.Writable {
		return errors.New("Эта характеристика доступна только для чтения.")
	}
	valid := false
	switch p.kind {
	case "boolValue":
		_, valid = value.(bool)
	case "intValue", "longValue":
		if n, ok := value.(json.Number); ok {
			_, e := n.Int64()
			valid = e == nil
		}
	case "doubleValue":
		if n, ok := value.(json.Number); ok {
			_, e := n.Float64()
			valid = e == nil
		}
	case "stringValue":
		_, valid = value.(string)
	}
	if !valid {
		return errors.New("Значение не подходит для этой характеристики.")
	}
	return s.call(ctx, c, "characteristic", "update", dict{"aId": p.a, "sId": p.s, "cId": p.c, "control": dict{"value": dict{p.kind: value}}}, nil)
}

func (p point) label() string {
	name := strings.TrimSpace(p.ServiceName)
	if name == "" {
		name = p.Device
	} else if name != p.Device && p.Device != "" {
		name += " (" + p.Device + ")"
	}
	return clipped(name+" · "+p.Room) + " [" + p.Key + "]"
}

func (s *session) confirmPower(ctx context.Context, cfg config, target point, on bool) error {
	for _, delay := range []time.Duration{0, 200 * time.Millisecond, 500 * time.Millisecond} {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}
		var result struct {
			device
			Accessory *device
		}
		if err := s.call(ctx, cfg, "accessory", "get", dict{"id": target.a, "expand": "services,characteristics"}, &result); err != nil {
			return err
		}
		d := result.device
		if result.Accessory != nil {
			d = *result.Accessory
		}
		for _, p := range points([]device{d}, nil) {
			if p.Key == target.Key && p.power() && (p.Value == on || p.Name == "Active" && ((on && p.Value == float64(1)) || (!on && p.Value == float64(0)))) {
				return nil
			}
		}
	}
	return errors.New("Sprut.hub принял команду, но не подтвердил состояние выбранного канала.")
}
