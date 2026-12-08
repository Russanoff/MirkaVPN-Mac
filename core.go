package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode"
)

const probeURL = "https://www.gstatic.com/generate_204"
const checkBytes = 100 * 1024

// ---- локальное API ядра ----------------------------------------------------------------------------------

func (d *daemon) coreReq(method, path string, body []byte, timeout time.Duration) ([]byte, error) {
	d.mu.Lock()
	secret, port := d.secret, d.apiPort
	d.mu.Unlock()
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := http.Client{Timeout: timeout}
	r, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if r.StatusCode < 200 || r.StatusCode > 299 {
		return nil, fmt.Errorf("HTTP %d", r.StatusCode)
	}
	return b, nil
}

func (d *daemon) coreGet(path string) ([]byte, error) {
	return d.coreReq("GET", path, nil, 5*time.Second)
}

func (d *daemon) coreSelect(tag string) error {
	if tag == "" {
		tag = "auto"
	}
	b, _ := json.Marshal(map[string]string{"name": tag})
	_, err := d.coreReq("PUT", "/proxies/proxy", b, 5*time.Second)
	return err
}

func (d *daemon) nowOf(group string) string {
	b, err := d.coreGet("/proxies/" + url.PathEscape(group))
	if err != nil {
		return ""
	}
	var p struct {
		Now string `json:"now"`
	}
	_ = json.Unmarshal(b, &p)
	return p.Now
}

// current: через какой узел идёт трафик (с учётом «Авто»).
func (d *daemon) current() string {
	now := d.nowOf("proxy")
	if now == "auto" {
		now = d.nowOf("auto")
	}
	return now
}

// delay: отклик узла в мс, 0 - не отвечает.
func (d *daemon) delay(tag string) int {
	b, err := d.coreReq("GET", "/proxies/"+url.PathEscape(tag)+"/delay?url="+url.QueryEscape(probeURL)+"&timeout=5000", nil, 7*time.Second)
	if err != nil {
		return 0
	}
	var r struct {
		Delay int `json:"delay"`
	}
	_ = json.Unmarshal(b, &r)
	return r.Delay
}

// candidates: узлы «Авто», сначала с лучшим откликом по последней проверке ядра.
func (d *daemon) candidates() []string {
	b, err := d.coreGet("/proxies")
	if err != nil {
		return nil
	}
	var r struct {
		Proxies map[string]struct {
			All     []string `json:"all"`
			History []struct {
				Delay int `json:"delay"`
			} `json:"history"`
		} `json:"proxies"`
	}
	if json.Unmarshal(b, &r) != nil {
		return nil
	}
	tags := append([]string(nil), r.Proxies["auto"].All...)
	last := func(t string) int {
		h := r.Proxies[t].History
		if len(h) == 0 || h[len(h)-1].Delay <= 0 {
			return 1 << 30
		}
		return h[len(h)-1].Delay
	}
	sort.SliceStable(tags, func(i, j int) bool { return last(tags[i]) < last(tags[j]) })
	return tags
}

// realCheck: скачать через VPN 100 КБ. Лёгкая проверка ядра (только заголовки) проходит и тогда,
// когда провайдер «душит» соединение после первых килобайт, а эта - нет.
func (d *daemon) realCheck() bool {
	d.mu.Lock()
	port := d.probePort
	d.mu.Unlock()
	proxy, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	c := http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}}
	r, err := c.Get(fmt.Sprintf("https://speed.cloudflare.com/__down?bytes=%d", checkBytes))
	if err != nil {
		return false
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return false
	}
	n, _ := io.Copy(io.Discard, io.LimitReader(r.Body, checkBytes))
	return n >= checkBytes
}

func defaultIface() string {
	out, _ := exec.Command("route", "-n", "get", "default").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "interface:") {
			return strings.TrimSpace(strings.TrimPrefix(l, "interface:"))
		}
	}
	return ""
}

// autoGuard: сторож режима «Авто» (как в Android). После включения, при смене сети, после сна, при выборе «Авто»
// и раз в 5 минут - настоящая проверка; каждые 20 с - лёгкая проверка текущего узла, при её провале - настоящая.
// Интернет не идёт - перебираем узлы (лучшие первыми), пока не найдём рабочий; неудачные 10 минут не пробуем.
func (d *daemon) autoGuard(gen int) {
	bad := map[string]time.Time{}
	var lastReal time.Time
	force := true
	iface := defaultIface()
	time.Sleep(1500 * time.Millisecond)
	for d.alive(gen) {
		d.mu.Lock()
		auto := d.st.Server == ""
		d.mu.Unlock()
		if i := defaultIface(); i != iface {
			iface, force = i, true
		}
		if auto {
			d.guardStep(gen, bad, &lastReal, force)
		}
		force = false
		before := time.Now()
		select {
		case <-d.recheck:
			force = true
		case <-time.After(20 * time.Second):
		}
		if time.Since(before) > 60*time.Second { // компьютер спал
			force = true
		}
	}
}

func (d *daemon) guardStep(gen int, bad map[string]time.Time, lastReal *time.Time, force bool) {
	now := d.current()
	if now == "" {
		return
	}
	if !force && time.Since(*lastReal) < 5*time.Minute && (d.delay(now) > 0 || d.delay(now) > 0) {
		return
	}
	*lastReal = time.Now()
	if d.realCheck() {
		return
	}
	log.Printf("авто: через %s интернет не идёт, ищу рабочий сервер", now)
	t := time.Now()
	for k, v := range bad {
		if t.Sub(v) > 10*time.Minute {
			delete(bad, k)
		}
	}
	bad[now] = t
	for _, tag := range d.candidates() {
		if _, isBad := bad[tag]; isBad {
			continue
		}
		d.mu.Lock()
		stillAuto := d.st.Server == ""
		d.mu.Unlock()
		if !d.alive(gen) || !stillAuto {
			return
		}
		if d.coreSelect(tag) != nil {
			continue
		}
		if d.realCheck() {
			log.Printf("авто: перешли на %s", tag)
			d.mu.Lock()
			d.line = ""
			d.mu.Unlock()
			return
		}
		bad[tag] = time.Now()
	}
	for k := range bad {
		delete(bad, k)
	}
	_ = d.coreSelect("")
	log.Printf("авто: ни через один сервер интернет не идёт (нет сети или всё заблокировано), оставил выбор ядру")
}

// lineLoop: строка «🇳🇱 Нидерланды · 45 мс» для окна, раз в 10 секунд.
func (d *daemon) lineLoop(gen int) {
	for d.alive(gen) {
		now := d.current()
		line := ""
		if now != "" {
			line = flag(now) + " " + pretty(now)
			if ms := d.delay(now); ms > 0 {
				line += fmt.Sprintf(" · %d мс", ms)
			} else {
				line += " · нет отклика"
			}
		}
		d.mu.Lock()
		if d.gen == gen {
			d.line = line
		}
		d.mu.Unlock()
		for i := 0; i < 20 && d.alive(gen); i++ {
			time.Sleep(500 * time.Millisecond)
			d.mu.Lock()
			empty := d.line == ""
			d.mu.Unlock()
			if empty { // сменили сервер - обновить сразу
				break
			}
		}
	}
}

// ---- названия серверов (как в Android) ------------------------------------------------------------------

func flag(tag string) string {
	for i, r := range tag {
		if unicode.IsLetter(r) {
			return tag[:i]
		}
	}
	return tag
}

func pretty(tag string) string {
	t := strings.TrimPrefix(tag, flag(tag))
	b := strings.ToLower(t)
	country := ""
	switch {
	case strings.HasPrefix(b, "german"):
		country = "Германия"
	case strings.HasPrefix(b, "nederl"):
		country = "Нидерланды"
	case strings.HasPrefix(b, "poland"):
		country = "Польша"
	case strings.HasPrefix(b, "ru-usa"):
		country = "США (РФ)"
	case strings.HasPrefix(b, "usa"):
		country = "США"
	default:
		if f := strings.FieldsFunc(t, func(r rune) bool { return !unicode.IsLetter(r) }); len(f) > 0 {
			country = f[0]
		} else {
			country = tag
		}
	}
	switch {
	case strings.Contains(t, "(GE)"):
		country += " (GE)"
	case strings.Contains(t, "(PL)"):
		country += " (PL)"
	}
	return country
}

type serverItem struct {
	Tag   string `json:"tag"`
	Label string `json:"label"`
}

func serverList(config []byte) []serverItem {
	var c struct {
		Outbounds []struct {
			Type      string `json:"type"`
			Tag       string `json:"tag"`
			Flow      string `json:"flow"`
			Transport *struct {
				Type string `json:"type"`
			} `json:"transport"`
		} `json:"outbounds"`
	}
	if json.Unmarshal(config, &c) != nil {
		return []serverItem{}
	}
	res := []serverItem{}
	seen := map[string]int{}
	for _, o := range c.Outbounds {
		p := ""
		switch {
		case o.Type == "hysteria2":
			p = "HY2"
		case o.Type == "vless" && strings.Contains(o.Flow, "vision"):
			p = "Vision"
		case o.Type == "vless" && o.Transport != nil && o.Transport.Type == "grpc":
			p = "gRPC"
		case o.Type == "vless":
			p = "VLESS"
		default:
			continue
		}
		label := flag(o.Tag) + " " + pretty(o.Tag) + " · " + p
		seen[label]++
		if seen[label] > 1 {
			label = fmt.Sprintf("%s #%d", label, seen[label])
		}
		res = append(res, serverItem{o.Tag, label})
	}
	return res
}
