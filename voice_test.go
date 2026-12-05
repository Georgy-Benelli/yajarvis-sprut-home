package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNamedPower(t *testing.T) {
	var devices []device
	err := json.Unmarshal([]byte(`[{"id":1,"roomId":7,"services":[{"sId":2,"name":"Лампочка Спальня","type":"Lightbulb","characteristics":[{"cId":3,"control":{"type":"On","write":true,"value":{"boolValue":false}}}]},{"sId":4,"name":"Подсветка","type":"Lightbulb","characteristics":[{"cId":5,"control":{"type":"On","write":true,"value":{"boolValue":false}}}]}]},{"id":6,"roomId":8,"services":[{"sId":2,"name":"Ночник","type":"Lightbulb","characteristics":[{"cId":3,"control":{"type":"On","write":true,"value":{"boolValue":false}}}]}]}]`), &devices)
	if err != nil {
		t.Fatal(err)
	}
	all := points(devices, map[int]string{7: "Спальня", 8: "Детская"})
	for q, n := range map[string]int{"ночник": 2, "ночник в спальне": 1, "лампочку в спальне": 1, "подсветку в спальне": 1, "ночник на кухне": 0, "всю квартиру": 0} {
		hits := voiceTargets(all, q, "Лампочка Спальня=ночник")
		if len(hits) != n {
			t.Fatalf("%s: %v", q, hits)
		}
		if q == "ночник в спальне" && hits[0].Key != "1/2/3" {
			t.Fatal(hits)
		}
	}
	// Exercise the same plugin command RPC as the stock host against a simulated multi-room hub.
	var writes = make(chan map[string]any, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, e := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"json-rpc"}})
		if e != nil {
			return
		}
		defer ws.CloseNow()
		for {
			var req struct {
				ID     int
				Params map[string]map[string]map[string]any
			}
			if wsjson.Read(r.Context(), ws, &req) != nil {
				return
			}
			var reply any
			for group, ops := range req.Params {
				for op, args := range ops {
					switch group + "." + op {
					case "hub.list":
						reply = dict{"hubs": []dict{{"serial": "test"}}}
					case "room.list":
						reply = dict{"rooms": []dict{{"id": 7, "name": "Спальня"}, {"id": 8, "name": "Детская"}}}
					case "accessory.list":
						reply = dict{"accessories": devices}
					case "characteristic.update":
						writes <- args
						reply = dict{}
					case "accessory.get":
						d := devices[0]
						d.Services[0].Characteristics[0].Control.Value["boolValue"] = json.RawMessage("true")
						reply = dict{"accessory": d}
					}
					if wsjson.Write(r.Context(), ws, dict{"id": req.ID, "result": dict{group: dict{op: reply}}}) != nil {
						return
					}
				}
			}
		}
	}))
	defer srv.Close()
	p := plugin{cfg: config{Host: strings.TrimPrefix(srv.URL, "http://"), Token: "test", Aliases: "Лампочка Спальня=ночник"}}
	for _, phrase := range []string{"не включи ночник в спальне", "включи ночник", "включи ночник на кухне"} {
		p.command(context.Background(), phrase)
		if len(writes) != 0 {
			t.Fatal("unexpected write", phrase)
		}
	}
	result := p.command(context.Background(), "включи ночник в спальне")
	if result != "Включено." || len(writes) != 1 {
		t.Fatal(result, len(writes))
	}
	v := <-writes
	if v["aId"] != float64(1) || v["sId"] != float64(2) || v["cId"] != float64(3) {
		t.Fatal(v)
	}

}

func TestVoskWAVandFinal(t *testing.T) {
	var sent []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, e := websocket.Accept(w, r, nil)
		if e != nil {
			return
		}
		defer ws.CloseNow()
		if _, _, e = ws.Read(r.Context()); e != nil {
			return
		}
		typ, data, e := ws.Read(r.Context())
		if e != nil || typ != websocket.MessageBinary {
			return
		}
		sent = append([]byte(nil), data...)
		wsjson.Write(r.Context(), ws, dict{"partial": "включи"})
		ws.Read(r.Context())
		wsjson.Write(r.Context(), ws, dict{"text": "включи ночник в спальне"})
	}))
	defer srv.Close()
	wav := make([]byte, 48)
	copy(wav, "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], 40)
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], 1)
	binary.LittleEndian.PutUint32(wav[24:], 16000)
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], 4)
	copy(wav[44:], []byte{7, 0, 9, 0})
	raw, _ := json.Marshal(dict{"audio_b64": base64.StdEncoding.EncodeToString(wav), "format": "wav", "rate": 16000})
	p := plugin{cfg: config{VoskURL: "ws" + strings.TrimPrefix(srv.URL, "http")}}
	v := p.handle("stt.transcribe", raw)
	if res, ok := v.(dict); !ok || res["text"] != "включи ночник в спальне" || len(sent) != 4 {
		t.Fatal(v, sent)
	}
	wav[24] = 0
	if _, err := wavPCM(wav); err == nil {
		t.Fatal("bad rate")
	}
	for _, bad := range []string{"", "8.8.8.8:2700", "ws://user@192.168.1.1", "https://192.168.1.1"} {
		if _, e := voskURL(bad); e == nil {
			t.Fatal(bad)
		}
	}

}

func TestMultipleNamesAndRooms(t *testing.T) {
	bedroom := point{Key: "2/3/4", Room: "Спальня", Device: "Лампочка", ServiceName: "Подсветка", Service: "Lightbulb", Name: "On", Writable: true, kind: "boolValue"}
	kitchen := bedroom
	kitchen.Room = "Кухня"
	kitchen.Key = "5/6/7"
	all := []point{bedroom, kitchen}
	text := "Спальня / Подсветка = ночник, прикроватный свет\r\n5/6/7=лента;2/3/4=огонёк\nПодсветка=лампа"
	for _, target := range []string{"ночник", "прикроватный свет", "огонек", "в спальне подсветку", "лампочку в спальне", "свет в спальне", "лампу в спальне"} {
		hits := voiceTargets(all, target, text)
		if len(hits) != 1 || hits[0].Key != bedroom.Key {
			t.Fatalf("%s: %v", target, hits)
		}
	}
	if hits := voiceTargets(all, "лампу", text); len(hits) != 2 {
		t.Fatal(hits)
	}
	if hits := voiceTargets(all, "ленту на кухне", text); len(hits) != 1 || hits[0].Key != kitchen.Key {
		t.Fatal(hits)
	}
	var rules strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&rules, "2/3/4=имя %d\n", i)
	}
	if hits := voiceTargets(all, "имя 199", rules.String()); len(hits) != 1 {
		t.Fatal(hits)
	}
}

func TestLocalRouteKeepsFailureDistinctFromDecline(t *testing.T) {
	p := plugin{}
	for phrase, want := range map[string]string{"сколько будет два плюс два": "declined", "включи аквариум": "failed"} {
		raw, _ := json.Marshal(dict{"text": phrase})
		result, ok := p.handle("local.command", raw).(commandReply)
		if !ok || result.Status != want {
			t.Fatalf("%s: %+v", phrase, result)
		}
	}
}
