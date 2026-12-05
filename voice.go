package main

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
)

func normalized(text string) string {
	words := strings.FieldsFunc(strings.ReplaceAll(strings.ToLower(text), "ё", "е"), func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) })
	return strings.Join(words, " ")
}
func roomSuffix(room string) string {
	if s, ok := map[string]string{"гостиная": "в гостиной", "спальня": "в спальне", "кухня": "на кухне", "детская": "в детской", "столовая": "в столовой", "ванная": "в ванной", "коридор": "в коридоре", "балкон": "на балконе", "кабинет": "в кабинете", "туалет": "в туалете", "прихожая": "в прихожей", "зал": "в зале", "гараж": "в гараже"}[room]; ok {
		return s
	}
	return "в " + room
}
func objectName(name string) string {
	head, tail, _ := strings.Cut(name, " ")
	switch {
	case strings.HasSuffix(head, "ка") || head == "люстра" || head == "лампа" || head == "лента" || head == "карта":
		head = strings.TrimSuffix(head, "а") + "у"
	}
	return strings.TrimSpace(head + " " + tail)
}
func (p point) power() bool {
	return p.Writable && (p.Name == "On" && p.kind == "boolValue" || p.Name == "Active" && (p.kind == "intValue" || p.kind == "longValue"))
}

// Keep legacy semicolon-separated settings readable after upgrading to a multiline editor.
func parseAliases(text string) map[string][]string {
	aliases := make(map[string][]string)
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == ';' || r == '\r' }) {
		target, names, ok := strings.Cut(line, "=")
		target = normalized(target)
		if !ok || target == "" {
			continue
		}
		for _, raw := range strings.Split(names, ",") {
			if name := normalized(raw); name != "" {
				aliases[target] = append(aliases[target], name)
			}
		}
	}
	return aliases
}

func matchesSpokenName(target, name, room string) bool {
	if name == "" {
		return false
	}
	for _, form := range []string{name, objectName(name)} {
		if target == form {
			return true
		}
		if room != "" {
			where := roomSuffix(room)
			if target == form+" "+where || target == where+" "+form || target == form+" "+room {
				return true
			}
		}
	}
	return false
}

func voiceTargets(all []point, target, settings string) []point {
	aliases := parseAliases(settings)
	var named, byType []point
	for _, p := range all {
		if !p.power() {
			continue
		}
		room, service, device := normalized(p.Room), normalized(p.ServiceName), normalized(p.Device)
		selector := []string{normalized(p.Key)}
		names := []string{service, device}
		for _, name := range []string{service, device} {
			if name == "" {
				continue
			}
			selector = append(selector, name)
			if room != "" {
				selector = append(selector, room+" "+name)
				names = append(names, strings.TrimSuffix(name, " "+room))
				if name == device && service != "" && service != device {
					names = append(names, device+" "+service)
				}
			}
		}
		for _, key := range selector {
			names = append(names, aliases[key]...)
		}
		matched := false
		for _, name := range names {
			if matchesSpokenName(target, name, room) {
				matched = true
				break
			}
		}
		if matched {
			named = append(named, p)
			continue
		}
		if p.Service == "Lightbulb" && matchesSpokenName(target, "свет", room) {
			byType = append(byType, p)
		}
	}
	if len(named) > 0 {
		return named
	}
	return byType
}

type commandReply struct {
	Status string `json:"status"`
	Answer string `json:"answer,omitempty"`
}

func (p *plugin) command(ctx context.Context, text string) any {
	if p.cfg.Host == "" || p.cfg.Token == "" {
		return nil
	}
	result := p.routeCommand(ctx, text)
	if result.Status == "declined" {
		return nil
	}
	return result.Answer
}

func (p *plugin) routeCommand(ctx context.Context, text string) commandReply {
	text = strings.TrimPrefix(normalized(text), "джарвис ")
	verb, target, ok := strings.Cut(text, " ")
	if !ok || (verb != "включи" && verb != "выключи") {
		return commandReply{Status: "declined"}
	}
	if p.cfg.Host == "" || p.cfg.Token == "" {
		return commandReply{"failed", "Проверьте подключение Sprut.hub."}
	}
	s, e := connect(ctx, p.cfg)
	if e != nil {
		return commandReply{"failed", e.Error()}
	}
	defer s.ws.CloseNow()
	all, e := s.catalog(ctx, p.cfg)
	if e != nil {
		return commandReply{"failed", e.Error()}
	}
	hits := voiceTargets(all, target, p.cfg.Aliases)
	if target == "свет" && p.bound.Host == p.cfg.Host && p.bound.Serial == s.serial {
		hits = nil
		for _, v := range all {
			if v.Key == p.bound.Key && v.light() {
				hits = []point{v}
				break
			}
		}
	}
	if len(hits) == 0 {
		return commandReply{Status: "declined"}
	}
	if len(hits) > 1 {
		return commandReply{"failed", "Не удалось выбрать один канал. Назовите комнату или задайте отдельное голосовое имя."}
	}
	v := hits[0]
	on := verb == "включи"
	var value any = on
	if v.Name == "Active" {
		value = json.Number("0")
		if on {
			value = json.Number("1")
		}
	}
	if e := s.set(ctx, p.cfg, v, value); e != nil {
		return commandReply{"failed", e.Error()}
	}
	if e := s.confirmPower(ctx, p.cfg, v, on); e != nil {
		return commandReply{"failed", e.Error()}
	}
	if on {
		return commandReply{"handled", "Включено."}
	}
	return commandReply{"handled", "Выключено."}
}
