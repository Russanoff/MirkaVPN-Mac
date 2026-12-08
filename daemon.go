package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

type savedState struct {
	Token  string `json:"token"`
	Server string `json:"server"`  // "" - «Авто»
	WantOn bool   `json:"want_on"` // был включён - включить снова после перезагрузки
}

type meInfo struct {
	Active   bool    `json:"active"`
	DaysLeft int     `json:"days_left"`
	EndsAt   *string `json:"ends_at"`
}

type daemon struct {
	mu        sync.Mutex
	st        savedState
	status    string // off | connecting | on
	errMsg    string
	line      string // «🇳🇱 Нидерланды · 45 мс»
	me        *meInfo
	meAt      time.Time
	config    []byte // последний конфиг с сервера
	cmd       *exec.Cmd
	done      chan struct{} // закрывается, когда процесс ядра завершился
	gen       int           // номер подключения: всё, что запущено для старого подключения, само останавливается
	secret    string
	uiPort    int
	apiPort   int // локальное API ядра (clash_api), свободный порт на каждое подключение
	probePort int // вход ядра для проверки «идёт ли интернет»
	uiKey     string
	recheck   chan struct{}
}

var d *daemon

func runDaemon() {
	if os.Geteuid() != 0 && !devMode {
		log.Fatal("служба должна работать от root")
	}
	_ = os.MkdirAll(Dir, 0o755)
	logFile := filepath.Join(Dir, "mirka.log")
	if fi, err := os.Stat(logFile); err == nil && fi.Size() > 1<<20 {
		_ = os.Rename(logFile, logFile+".old")
	}
	if f, err := os.OpenFile(logFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		log.SetOutput(f)
	}
	log.SetFlags(log.Ldate | log.Ltime)
	log.Printf("служба %s: старт", Version)

	d = &daemon{status: "off", recheck: make(chan struct{}, 1)}
	d.uiKey = loadOrCreateKey()
	if b, err := os.ReadFile(filepath.Join(Dir, "state.json")); err == nil {
		_ = json.Unmarshal(b, &d.st)
	}
	d.config, _ = os.ReadFile(filepath.Join(Dir, "config.json"))
	// если служба в прошлый раз была убита: ядро могло остаться (держит туннель и порты), DNS - подменённым
	_ = exec.Command("pkill", "-f", filepath.Join(Dir, "sing-box")+" run").Run()
	restoreDNS()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		log.Printf("служба: остановка")
		d.stopCore()
		os.Exit(0)
	}()

	if d.st.Token != "" && d.st.WantOn {
		go d.connect()
	}
	go d.background()

	mux := http.NewServeMux()
	mux.HandleFunc("/", d.handle)
	var ln net.Listener
	for p := UIPortMin; p < UIPortMin+100 && ln == nil; p++ {
		if l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			ln, d.uiPort = l, p
		}
	}
	if ln == nil {
		log.Fatal("нет свободного порта для окна управления")
	}
	_ = os.WriteFile(filepath.Join(Dir, "ui.port"), []byte(strconv.Itoa(d.uiPort)), 0o644)
	log.Printf("окно управления: порт %d", d.uiPort)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}

func loadOrCreateKey() string {
	p := filepath.Join(Dir, "ui.key")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b))
	}
	k := randHex(24)
	_ = os.WriteFile(p, []byte(k), 0o644) // читает значок приложения (пользователь); с ключом - только этот компьютер
	return k
}

// freePort: свободный порт на 127.0.0.1, который сейчас никем не занят.
func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (d *daemon) save() {
	b, _ := json.Marshal(d.st)
	_ = os.WriteFile(filepath.Join(Dir, "state.json"), b, 0o600)
}

// ---- сервер МиркаВПН -------------------------------------------------------------------------------------

type apiError struct {
	code int
	body string
}

func (e *apiError) Error() string { return fmt.Sprintf("HTTP %d", e.code) }

func callAPI(method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, BaseURL+path, rd)
	req.Header.Set("User-Agent", "MirkaVPN-Mac/"+Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c := http.Client{Timeout: 30 * time.Second}
	r, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if r.StatusCode < 200 || r.StatusCode > 299 {
		return nil, &apiError{r.StatusCode, string(b)}
	}
	return b, nil
}

func fetchMe(token string) (*meInfo, error) {
	b, err := callAPI("GET", "/app/v1/me/"+token, nil)
	if err != nil {
		return nil, err
	}
	var m meInfo
	return &m, json.Unmarshal(b, &m)
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)

// parseToken: ссылка подписки (…/subs/<токен>, …/t/<токен>, mirkavpn://login/<токен>) или сам токен.
func parseToken(s string) string {
	s = strings.TrimSpace(s)
	s = strings.SplitN(s, "#", 2)[0]
	s = strings.SplitN(s, "?", 2)[0]
	s = strings.TrimRight(s, "/")
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	if tokenRe.MatchString(s) {
		return s
	}
	return ""
}

func (d *daemon) login(code, link string) error {
	var token string
	if strings.TrimSpace(link) != "" {
		token = parseToken(link)
		if token == "" {
			return errors.New("Это не похоже на ссылку подписки")
		}
		if _, err := fetchMe(token); err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.code == 404 {
				return errors.New("Подписка по этой ссылке не найдена")
			}
			return errors.New("Нет связи с сервером. Проверьте интернет.")
		}
	} else {
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, code)
		if len(digits) != 8 {
			return errors.New("Код - 8 цифр, его даёт бот кнопкой «📱 Приложение»")
		}
		b, err := callAPI("POST", "/app/v1/login", map[string]string{"code": digits})
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && ae.code >= 400 && ae.code < 500 {
				return errors.New("Код неверный или устарел. Получите новый в боте.")
			}
			return errors.New("Нет связи с сервером. Проверьте интернет.")
		}
		var r struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(b, &r) != nil || r.Token == "" {
			return errors.New("Сервер ответил непонятно, попробуйте ещё раз")
		}
		token = r.Token
	}
	cfg, err := callAPI("GET", "/app/v1/config/"+token, nil)
	if err != nil {
		return errors.New("Не удалось получить список серверов, попробуйте ещё раз")
	}
	me, _ := fetchMe(token)
	d.mu.Lock()
	d.st = savedState{Token: token}
	d.config = cfg
	d.me, d.meAt = me, time.Now()
	d.save()
	d.mu.Unlock()
	_ = os.WriteFile(filepath.Join(Dir, "config.json"), cfg, 0o600)
	log.Printf("вход выполнен")
	return nil
}

func (d *daemon) logout() {
	d.disconnect()
	d.mu.Lock()
	d.st = savedState{}
	d.config, d.me = nil, nil
	d.save()
	d.mu.Unlock()
	_ = os.Remove(filepath.Join(Dir, "config.json"))
	log.Printf("выход")
}

// ---- ядро ------------------------------------------------------------------------------------------------

func (d *daemon) setStatus(s, errMsg string) {
	d.mu.Lock()
	d.status, d.errMsg = s, errMsg
	if s != "on" {
		d.line = ""
	}
	d.mu.Unlock()
}

// buildRunConfig: конфиг с сервера + то, что нужно на компьютере (туннель, локальное API, вход для проверки).
func buildRunConfig(raw []byte, server, secret string, apiPort, probePort int) ([]byte, error) {
	var c map[string]any
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	ins, _ := c["inbounds"].([]any)
	for _, x := range ins {
		if in, ok := x.(map[string]any); ok && in["type"] == "tun" {
			in["stack"] = "gvisor"
			in["address"] = []any{"172.19.0.1/30", "fdfe:dcba:9876::1/126"} // IPv6 тоже в туннель, чтобы не шёл мимо
		}
	}
	if devMode { // проверка без root: вместо туннеля локальный прокси
		ins = []any{map[string]any{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": 20809}}
	}
	ins = append(ins, map[string]any{"type": "mixed", "tag": "probe-in", "listen": "127.0.0.1", "listen_port": probePort})
	c["inbounds"] = ins
	outs, _ := c["outbounds"].([]any)
	tags := map[string]bool{}
	for _, x := range outs {
		if o, ok := x.(map[string]any); ok {
			if t, _ := o["tag"].(string); t != "" {
				tags[t] = true
			}
		}
	}
	for _, x := range outs {
		o, ok := x.(map[string]any)
		if !ok {
			continue
		}
		if devMode && o["tag"] == os.Getenv("MIRKA_DEV_BREAK") { // проверка сторожа: «сломать» узел
			o["server_port"] = 1
		}
		if o["type"] == "urltest" || o["type"] == "selector" {
			o["interrupt_exist_connections"] = true
		}
		if o["tag"] == "proxy" && server != "" && tags[server] {
			o["default"] = server
		}
	}
	c["log"] = map[string]any{"level": "info", "timestamp": true, "output": filepath.Join(Dir, "box.log")}
	c["experimental"] = map[string]any{"clash_api": map[string]any{
		"external_controller": fmt.Sprintf("127.0.0.1:%d", apiPort), "secret": secret}}
	return json.Marshal(c)
}

func (d *daemon) connect() {
	d.mu.Lock()
	if d.status != "off" || d.st.Token == "" {
		d.mu.Unlock()
		return
	}
	d.gen++
	gen := d.gen
	d.status, d.errMsg = "connecting", ""
	d.st.WantOn = true
	d.save()
	token, server := d.st.Token, d.st.Server
	d.mu.Unlock()
	log.Printf("подключение")

	fail := func(msg string) {
		log.Printf("ошибка подключения: %s", msg)
		d.stopCore()
		d.mu.Lock()
		if d.gen == gen {
			d.status, d.errMsg, d.line = "off", msg, ""
		}
		d.mu.Unlock()
	}

	raw, err := callAPI("GET", "/app/v1/config/"+token, nil)
	if err == nil {
		_ = os.WriteFile(filepath.Join(Dir, "config.json"), raw, 0o600)
		d.mu.Lock()
		d.config = raw
		d.mu.Unlock()
	} else {
		var ae *apiError
		if errors.As(err, &ae) && ae.code == 404 {
			fail("Подписка не найдена или закончилась. Продлите в боте.")
			return
		}
		d.mu.Lock()
		raw = d.config
		d.mu.Unlock()
		if len(raw) == 0 {
			fail("Нет связи с сервером. Проверьте интернет.")
			return
		}
		log.Printf("сервер не ответил (%v), беру сохранённый список серверов", err)
	}
	secret := randHex(16)
	apiPort, probePort := freePort(), freePort()
	for probePort == apiPort {
		probePort = freePort()
	}
	if apiPort == 0 || probePort == 0 {
		fail("Нет свободных портов на компьютере")
		return
	}
	run, err := buildRunConfig(raw, server, secret, apiPort, probePort)
	if err != nil {
		fail("Испорченная конфигурация: " + err.Error())
		return
	}
	runPath := filepath.Join(Dir, "run.json")
	if err := os.WriteFile(runPath, run, 0o600); err != nil {
		fail(err.Error())
		return
	}
	_ = os.Truncate(filepath.Join(Dir, "box.log"), 0)
	cmd := exec.Command(filepath.Join(Dir, "sing-box"), "run", "-c", runPath, "-D", Dir)
	if err := cmd.Start(); err != nil {
		fail("Не запускается ядро: " + err.Error())
		return
	}
	exited := make(chan struct{})
	d.mu.Lock()
	d.cmd, d.done, d.secret, d.apiPort, d.probePort = cmd, exited, secret, apiPort, probePort
	d.mu.Unlock()
	go func() {
		_ = cmd.Wait()
		close(exited)
		d.mu.Lock()
		unexpected := d.cmd == cmd && d.status != "off"
		if d.cmd == cmd {
			d.cmd = nil
		}
		want := d.st.WantOn
		d.mu.Unlock()
		if unexpected {
			log.Printf("ядро остановилось само: %s", lastLines(filepath.Join(Dir, "box.log"), 3))
			restoreDNS()
			d.setStatus("off", "Ядро остановилось, переподключаюсь…")
			if want {
				time.Sleep(5 * time.Second)
				d.mu.Lock()
				again := d.gen == gen && d.status == "off" && d.st.WantOn
				d.mu.Unlock()
				if again {
					d.connect()
				}
			}
		}
	}()
	// ждём, когда ядро ответит
	up := false
	for i := 0; i < 40 && !up; i++ {
		select {
		case <-exited:
			fail("Ядро не запустилось: " + lastLines(filepath.Join(Dir, "box.log"), 2))
			return
		case <-time.After(250 * time.Millisecond):
		}
		_, err := d.coreGet("/version")
		up = err == nil
	}
	if !up {
		fail("Ядро не ответило")
		return
	}
	if err := setDNS(); err != nil {
		log.Printf("DNS: %v", err)
	}
	d.mu.Lock()
	if d.gen != gen {
		d.mu.Unlock()
		return
	}
	d.status = "on"
	d.mu.Unlock()
	log.Printf("подключено")
	go d.autoGuard(gen)
	go d.lineLoop(gen)
}

func (d *daemon) stopCore() {
	d.mu.Lock()
	cmd, done := d.cmd, d.done
	d.cmd, d.done = nil, nil
	d.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}
	restoreDNS()
}

func (d *daemon) disconnect() {
	d.mu.Lock()
	d.gen++
	d.st.WantOn = false
	d.save()
	d.status, d.errMsg, d.line = "off", "", ""
	d.mu.Unlock()
	d.stopCore()
	log.Printf("отключено")
}

func (d *daemon) alive(gen int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.gen == gen && d.status == "on"
}

func lastLines(path string, n int) string {
	b, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(stripANSI(string(b))), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	s := strings.Join(lines, " | ")
	if len(s) > 300 {
		s = s[len(s)-300:]
	}
	return s
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// background: срок подписки раз в 30 минут.
func (d *daemon) background() {
	for {
		d.mu.Lock()
		token, stale := d.st.Token, time.Since(d.meAt) > 30*time.Minute
		d.mu.Unlock()
		if token != "" && stale {
			if me, err := fetchMe(token); err == nil {
				d.mu.Lock()
				d.me, d.meAt = me, time.Now()
				d.mu.Unlock()
			}
		}
		time.Sleep(time.Minute)
	}
}

// ---- DNS: на время VPN системный DNS - адрес внутри туннеля (иначе запросы идут к роутеру мимо VPN) ------------

func networkServices() []string {
	out, err := exec.Command("networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return nil
	}
	var res []string
	for i, l := range strings.Split(string(out), "\n") {
		l = strings.TrimSpace(l)
		if i == 0 || l == "" || strings.HasPrefix(l, "*") { // заголовок и выключенные службы
			continue
		}
		res = append(res, l)
	}
	return res
}

func dnsBackupPath() string { return filepath.Join(Dir, "dns-backup.json") }

func setDNS() error {
	if devMode {
		return nil
	}
	backup := map[string][]string{}
	if _, err := os.Stat(dnsBackupPath()); err != nil { // уже подменён - старую копию не затираем
		for _, s := range networkServices() {
			out, _ := exec.Command("networksetup", "-getdnsservers", s).Output()
			var list []string
			for _, l := range strings.Split(string(out), "\n") {
				l = strings.TrimSpace(l)
				if l != "" && !strings.Contains(l, " ") {
					list = append(list, l)
				}
			}
			backup[s] = list
		}
		b, _ := json.Marshal(backup)
		if err := os.WriteFile(dnsBackupPath(), b, 0o600); err != nil {
			return err
		}
	}
	for _, s := range networkServices() {
		_ = exec.Command("networksetup", "-setdnsservers", s, TunDNS).Run()
	}
	flushDNS()
	return nil
}

func restoreDNS() {
	if devMode {
		return
	}
	b, err := os.ReadFile(dnsBackupPath())
	if err != nil {
		return
	}
	backup := map[string][]string{}
	_ = json.Unmarshal(b, &backup)
	for s, list := range backup {
		args := []string{"-setdnsservers", s}
		if len(list) == 0 {
			args = append(args, "Empty")
		} else {
			args = append(args, list...)
		}
		_ = exec.Command("networksetup", args...).Run()
	}
	_ = os.Remove(dnsBackupPath())
	flushDNS()
	log.Printf("DNS восстановлен")
}

func flushDNS() {
	_ = exec.Command("dscacheutil", "-flushcache").Run()
	_ = exec.Command("killall", "-HUP", "mDNSResponder").Run()
}

// ---- окно управления ------------------------------------------------------------------------------------

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (d *daemon) handle(w http.ResponseWriter, r *http.Request) {
	// только этот компьютер и только наш адрес (защита от чужих сайтов, подставляющих свой домен на 127.0.0.1)
	if h := r.Host; h != fmt.Sprintf("127.0.0.1:%d", d.uiPort) && h != fmt.Sprintf("localhost:%d", d.uiPort) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("X-Frame-Options", "DENY")
	switch r.URL.Path {
	case "/":
		b, _ := webFS.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
		return
	case "/logo.png":
		b, _ := webFS.ReadFile("web/logo.png")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(b)
		return
	case "/api/version":
		_, _ = io.WriteString(w, Version)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Key")), []byte(d.uiKey)) != 1 {
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		Code, Link, Tag string
	}
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&in)
	}
	switch r.URL.Path {
	case "/api/state":
		writeJSON(w, d.stateJSON())
	case "/api/login":
		if err := d.login(in.Code, in.Link); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	case "/api/logout":
		d.logout()
		writeJSON(w, map[string]any{"ok": true})
	case "/api/connect":
		go d.connect()
		writeJSON(w, map[string]any{"ok": true})
	case "/api/disconnect":
		d.disconnect()
		writeJSON(w, map[string]any{"ok": true})
	case "/api/server":
		d.chooseServer(in.Tag)
		writeJSON(w, map[string]any{"ok": true})
	case "/api/cabinet":
		d.mu.Lock()
		token := d.st.Token
		d.mu.Unlock()
		b, err := callAPI("POST", "/app/v1/cabinet-link/"+token, nil)
		var res struct {
			URL string `json:"url"`
		}
		if err != nil || json.Unmarshal(b, &res) != nil {
			writeJSON(w, map[string]any{"error": "Не удалось открыть кабинет"})
			return
		}
		writeJSON(w, map[string]any{"url": res.URL})
	case "/api/log":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, tail(filepath.Join(Dir, "mirka.log"), 60)+"\n\n---- ядро ----\n"+tail(filepath.Join(Dir, "box.log"), 120))
	case "/api/uninstall":
		writeJSON(w, map[string]any{"ok": true})
		go d.uninstall()
	default:
		http.NotFound(w, r)
	}
}

func tail(path string, n int) string {
	b, _ := os.ReadFile(path)
	lines := strings.Split(stripANSI(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (d *daemon) stateJSON() map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	res := map[string]any{"version": Version, "logged_in": d.st.Token != "", "status": d.status, "error": d.errMsg,
		"line": d.line, "server": d.st.Server, "servers": serverList(d.config), "bot": BotURL}
	if d.me != nil {
		res["me"] = d.me
	}
	return res
}

func (d *daemon) chooseServer(tag string) {
	d.mu.Lock()
	d.st.Server = tag
	d.save()
	on := d.status == "on"
	d.line = ""
	d.mu.Unlock()
	log.Printf("выбор сервера: %s", map[bool]string{true: "Авто", false: tag}[tag == ""])
	if on {
		_ = d.coreSelect(tag)
		if tag == "" {
			d.kick()
		}
	}
}

func (d *daemon) kick() {
	select {
	case d.recheck <- struct{}{}:
	default:
	}
}

func (d *daemon) uninstall() {
	log.Printf("удаление")
	d.disconnect()
	time.Sleep(500 * time.Millisecond)
	// сначала файлы, последним - выгрузка службы (она остановит и нас)
	_ = os.Remove(PlistPath)
	_ = os.RemoveAll(Dir)
	_ = exec.Command("launchctl", "bootout", "system/"+Label).Run()
	os.Exit(0)
}
