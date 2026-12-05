package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestTypedCatalogAndUpdates(t *testing.T) {
	var devs []device
	if err := json.Unmarshal([]byte(`[{"id":12,"name":"Лампа","roomId":7,"services":[{"sId":2,"type":"Lightbulb","characteristics":[{"cId":3,"control":{"type":"On","write":true,"value":{"boolValue":false}}},{"cId":4,"control":{"type":"Brightness","write":true,"value":{"intValue":20}}},{"cId":5,"control":{"type":"CurrentTemperature","write":false,"value":{"doubleValue":21.1}}}]}]}]`), &devs); err != nil {
		t.Fatal(err)
	}
	all := points(devs, map[int]string{7: "Кухня"})
	if len(all) != 3 || !all[0].light() || all[1].light() || !matches(all[2], "кухня") {
		t.Fatal(all)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var writes []map[string]any
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		ws, e := websocket.Accept(w, r, nil)
		if e != nil {
			return
		}
		defer ws.CloseNow()
		for {
			var m map[string]any
			if wsjson.Read(ctx, ws, &m) != nil {
				return
			}
			writes = append(writes, m)
			if wsjson.Write(ctx, ws, dict{"event": "test"}) != nil {
				return
			}
			if wsjson.Write(ctx, ws, dict{"id": m["id"], "result": dict{"characteristic": dict{"update": dict{}}}}) != nil {
				return
			}
		}
	}))
	defer server.Close()
	ws, _, e := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if e != nil {
		t.Fatal(e)
	}
	s := session{ws: ws, serial: "test"}
	c := config{Token: "test"}
	if s.set(ctx, c, all[0], "false") == nil || s.set(ctx, c, all[2], json.Number("20")) == nil || s.set(ctx, c, all[1], json.Number("1.2")) == nil {
		t.Fatal("invalid update accepted")
	}
	if err := s.set(ctx, c, all[0], false); err != nil {
		t.Fatal(err)
	}
	if err := s.set(ctx, c, all[1], json.Number("37")); err != nil {
		t.Fatal(err)
	}
	ws.CloseNow()
	<-done
	if len(writes) != 2 {
		t.Fatal(writes)
	}
	for i, m := range writes {
		v := m["params"].(dict)["characteristic"].(dict)["update"].(dict)
		if m["serial"] != "test" || v["aId"] != float64(12) || v["sId"] != float64(2) || v["cId"] != float64(3+i) {
			t.Fatal(v)
		}
		val := v["control"].(dict)["value"].(dict)
		if i == 0 && val["boolValue"] != false || i == 1 && val["intValue"] != float64(37) {
			t.Fatal(val)
		}
	}
}
func TestLocalOnly(t *testing.T) {
	for _, host := range []string{"example.org", "10.0.0.1@8.8.8.8", "10.20.30.40/path", "1.1.1.1"} {
		if _, e := endpoint(host); e == nil {
			t.Fatal(host)
		}
	}
	if s, e := endpoint("10.20.30.40:80"); e != nil || s != "ws://10.20.30.40:80/spruthub" {
		t.Fatal(s, e)
	}
}

func TestChannelNames(t *testing.T) {
	var d device
	err := json.Unmarshal([]byte(`{"id":25,"name":"Лампочка","services":[{"sId":13,"type":"Lightbulb","name":"Подсветка","characteristics":[{"cId":15,"control":{"type":"On","write":true,"value":{"boolValue":false}}}]},{"sId":20,"type":"Lightbulb","name":"Свет","characteristics":[{"cId":22,"control":{"type":"On","write":true,"value":{"boolValue":true}}}]}]}`), &d)
	if err != nil {
		t.Fatal(err)
	}
	ps := points([]device{d}, nil)
	if len(ps) != 2 || !strings.Contains(ps[0].label(), "Подсветка") || !strings.Contains(ps[1].label(), "Свет") || !matches(ps[0], "подсветка") || matches(ps[1], "подсветка") || ps[1].Key != "25/20/22" {
		t.Fatal(ps)
	}
}
