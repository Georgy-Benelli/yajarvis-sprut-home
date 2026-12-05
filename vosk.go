package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/coder/websocket"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

func voskURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "ws://" + raw
	}
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "ws" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("Укажите локальный адрес Vosk, например ws://192.168.1.10:2700.")
	}
	ip, e := netip.ParseAddr(u.Hostname())
	if e != nil || !ip.IsPrivate() && !ip.IsLoopback() {
		return "", errors.New("Укажите локальный IP сервера Vosk.")
	}
	port := u.Port()
	if port == "" {
		port = "2700"
	}
	n, e := strconv.Atoi(port)
	if e != nil || n < 1 || n > 65535 {
		return "", errors.New("Некорректный порт Vosk.")
	}
	u.Host = net.JoinHostPort(ip.String(), port)
	return u.String(), nil
}

// Classic STT sends a WAV container. Only its PCM payload belongs on the Vosk socket.
func wavPCM(b []byte) ([]byte, error) {
	bad := errors.New("Ожидается WAV PCM16, моно, 16000 Гц.")
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, bad
	}
	size := int64(binary.LittleEndian.Uint32(b[4:8])) + 8
	if size < 12 || size > int64(len(b)) {
		return nil, bad
	}
	b = b[12:int(size)]
	valid := false
	for len(b) >= 8 {
		size := int64(binary.LittleEndian.Uint32(b[4:8]))
		if size > int64(len(b)-8) {
			return nil, bad
		}
		chunk := b[8 : 8+int(size)]
		switch string(b[:4]) {
		case "fmt ":
			valid = len(chunk) >= 16 && binary.LittleEndian.Uint16(chunk) == 1 && binary.LittleEndian.Uint16(chunk[2:]) == 1 && binary.LittleEndian.Uint32(chunk[4:]) == 16000 && binary.LittleEndian.Uint16(chunk[14:]) == 16
		case "data":
			if valid && len(chunk) > 0 && len(chunk)%2 == 0 {
				return chunk, nil
			}
			return nil, bad
		}
		next := 8 + int(size) + int(size%2)
		if next > len(b) {
			return nil, bad
		}
		b = b[next:]
	}
	return nil, bad
}

func recognize(ctx context.Context, address string, pcm []byte) (string, error) {
	endpoint, err := voskURL(address)
	if err != nil {
		return "", err
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ws, _, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		return "", errors.New("Сервер Vosk недоступен. Проверьте адрес и порт.")
	}
	defer ws.CloseNow()
	if err = ws.Write(ctx, websocket.MessageText, []byte(`{"config":{"sample_rate":16000}}`)); err != nil {
		return "", err
	}
	var texts []string
	read := func(final bool) error {
		_, b, e := ws.Read(ctx)
		if e != nil {
			return e
		}
		var v struct{ Text, Partial *string }
		if json.Unmarshal(b, &v) != nil || (v.Text == nil && (final || v.Partial == nil)) {
			return errors.New("Неожиданный ответ Vosk.")
		}
		if v.Text != nil && strings.TrimSpace(*v.Text) != "" {
			texts = append(texts, strings.TrimSpace(*v.Text))
		}
		return nil
	}
	for len(pcm) > 0 {
		n := min(len(pcm), 8000)
		if err = ws.Write(ctx, websocket.MessageBinary, pcm[:n]); err != nil {
			return "", err
		}
		if err = read(false); err != nil {
			return "", err
		}
		pcm = pcm[n:]
	}
	if err = ws.Write(ctx, websocket.MessageText, []byte(`{"eof":1}`)); err != nil {
		return "", err
	}
	if err = read(true); err != nil {
		return "", err
	}
	return strings.Join(texts, " "), nil
}
