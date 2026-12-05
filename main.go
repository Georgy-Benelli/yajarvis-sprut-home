package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"strings"
	"time"
)

type binding struct{ Host, Serial, Key string }
type plugin struct {
	cfg   config
	bound binding
}

func (p *plugin) apply(raw json.RawMessage) {
	var c config
	if json.Unmarshal(raw, &c) == nil {
		p.cfg = c
	}
}

type request struct {
	Action, Step, Value, Name string
	Arguments                 struct {
		Query, Key string
		Offset     int
		Value      any
	}
	On *bool
}

func tool(name, description string, properties dict, required ...string) dict {
	if required == nil {
		required = []string{}
	}
	return dict{"type": "function", "name": name, "description": description, "parameters": dict{"type": "object", "properties": properties, "required": required, "additionalProperties": false}}
}
func tools() []dict {
	str := dict{"type": "string"}
	return []dict{
		tool("sprut_devices", "Найти реальные устройства и их характеристики Sprut.hub, прочитать текущие значения. Поиск по комнате или названию. Для следующей страницы передай offset. Выбирай только однозначную цель.", dict{"query": str, "offset": dict{"type": "integer", "minimum": 0}}),
		tool("sprut_set", "Изменить одну доступную для записи характеристику по точному Key из sprut_devices. Используй только по явной просьбе пользователя и только для названного устройства. Уточни неоднозначную цель.", dict{"key": str, "value": dict{"anyOf": []dict{{"type": "boolean"}, {"type": "number"}, {"type": "string"}}}}, "key", "value")}
}
func clipped(s string) string {
	r := []rune(s)
	if len(r) > 110 {
		return string(r[:109]) + "…"
	}
	return s
}
func matches(p point, q string) bool {
	q = strings.ToLower(strings.TrimSpace(q))
	return strings.Contains(strings.ToLower(strings.Join([]string{p.Device, p.Room, p.Name, p.Service, p.ServiceName, p.Key}, " ")), q)
}
func toolResult(ctx context.Context, s *session, c config, all []point, r request) (any, error) {
	switch r.Name {
	case "sprut_devices":
		off := r.Arguments.Offset
		if off < 0 {
			return nil, errors.New("Укажите положительный offset.")
		}
		rows := []point{}
		seen := 0
		next := 0
		for _, p := range all {
			if !matches(p, r.Arguments.Query) {
				continue
			}
			if seen >= off {
				if len(rows) == 30 {
					next = seen
					break
				}
				rows = append(rows, p)
			}
			seen++
		}
		return dict{"items": rows, "next_offset": next}, nil
	case "sprut_set":
		for _, p := range all {
			if p.Key == r.Arguments.Key {
				if e := s.set(ctx, c, p, r.Arguments.Value); e != nil {
					return nil, e
				}
				return "Sprut.hub принял команду.", nil
			}
		}
		return nil, errors.New("Характеристика не найдена. Обновите список устройств.")
	}
	return nil, errors.New("Неизвестный инструмент.")
}
func (p *plugin) run(ctx context.Context, method string, r request) (any, error) {
	s, e := connect(ctx, p.cfg)
	if e != nil {
		return nil, e
	}
	defer s.ws.CloseNow()
	all, e := s.catalog(ctx, p.cfg)
	if e != nil {
		return nil, e
	}
	if method == "tool" {
		return toolResult(ctx, s, p.cfg, all, r)
	}
	if method == "local_light" {
		if r.On == nil {
			return nil, errors.New("Не задано действие со светом.")
		}
		hits := voiceTargets(all, "свет", p.cfg.Aliases)
		if p.bound.Key != "" && p.bound.Host == p.cfg.Host && p.bound.Serial == s.serial {
			for _, v := range all {
				if v.Key == p.bound.Key && v.light() {
					hits = []point{v}
					break
				}
			}
		}
		if len(hits) != 1 {
			return nil, errors.New("Назовите светильник и комнату в профиле с Vosk.")
		}
		v := hits[0]
		if e = s.set(ctx, p.cfg, v, *r.On); e != nil {
			return nil, e
		}
		if e = s.confirmPower(ctx, p.cfg, v, *r.On); e != nil {
			return nil, e
		}
		state := "выключен"
		if *r.On {
			state = "включён"
		}
		return dict{"handled": true, "ok": true, "silent": true, "answer": v.label() + " — " + state}, nil
	}
	if r.Action == "status" {
		devices := map[int]bool{}
		channels := 0
		for _, v := range all {
			devices[v.a] = true
			if v.power() {
				channels++
			}
		}
		return dict{"message": fmt.Sprintf("Связь есть. Устройств: %d. Каналов включения и выключения: %d. Назовите устройство и при необходимости комнату.", len(devices), channels)}, nil
	}
	return nil, errors.New("Неизвестное действие.")
}
func (p *plugin) handle(method string, raw json.RawMessage) any {
	switch method {
	case "init":
		var cfg struct{ Settings json.RawMessage }
		json.Unmarshal(raw, &cfg)
		p.apply(cfg.Settings)
		return dict{"api": 1, "tools": tools()}
	case "configure":
		p.apply(raw)
		return nil
	case "command":
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		return p.command(ctx, text)
	case "local.command", "voice.command":
		var args struct{ Text string }
		if err := json.Unmarshal(raw, &args); err != nil || args.Text == "" {
			return errors.New("Ожидается текст команды.")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		return p.routeCommand(ctx, args.Text)
	case "stt.transcribe":
		var req struct {
			Audio []byte `json:"audio_b64"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return errors.New("Некорректный запрос STT.")
		}
		pcm, err := wavPCM(req.Audio)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 38*time.Second)
		defer cancel()
		text, err := recognize(ctx, p.cfg.VoskURL, pcm)
		if err != nil {
			return err
		}
		return dict{"text": text}
	case "panel.action", "tool", "local_light":
	default:
		return nil
	}
	var r request
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if e := decoder.Decode(&r); e != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if method == "panel.action" && r.Action == "vosk" {
		if _, err := recognize(ctx, p.cfg.VoskURL, make([]byte, 3200)); err != nil {
			return dict{"message": err.Error()}
		}
		return dict{"message": "Vosk ответил по указанному адресу."}
	}
	v, e := p.run(ctx, method, r)
	if e == nil {
		return v
	}
	switch method {
	case "local_light":
		return dict{"handled": true, "ok": false, "silent": true, "answer": e.Error()}
	case "panel.action":
		return dict{"message": e.Error()}
	}
	return e.Error()
}
func main() {
	p := plugin{}
	if b, e := os.ReadFile("selected-light.json"); e == nil {
		json.Unmarshal(b, &p.bound)
	}
	for {
		var n uint32
		if binary.Read(os.Stdin, binary.LittleEndian, &n) != nil || n > 4<<20 {
			return
		}
		b := make([]byte, n)
		if _, e := io.ReadFull(os.Stdin, b); e != nil {
			return
		}
		var f struct {
			Method string
			Params json.RawMessage
		}
		if json.Unmarshal(b, &f) != nil || f.Method == "shutdown" {
			return
		}
		result := p.handle(f.Method, f.Params)
		reply := dict{"result": result}
		if err, ok := result.(error); ok {
			reply = dict{"error": err.Error()}
		}
		out, e := json.Marshal(reply)
		if e != nil {
			return
		}
		if binary.Write(os.Stdout, binary.LittleEndian, uint32(len(out))) != nil {
			return
		}
		if _, e = os.Stdout.Write(out); e != nil {
			return
		}
	}
}
