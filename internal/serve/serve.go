// Package serve exposes a ui.App over HTTP, so a thin client (a browser tab today, the desktop app in
// remote mode later) can drive a Conveyor that runs headless on another machine.
//
// The port is as good as a shell (agents run with bypassPermissions), so the model is: bind loopback only,
// reach it through your own tunnel (ssh -L), and log in with a one-time code that only someone with a
// shell on the server can mint (`conveyor otp`). There is one session; a new login takes it over.
package serve

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/JayaSuryaOolio/conveyor/internal/core"
	"github.com/JayaSuryaOolio/conveyor/internal/ui"
)

const (
	otpTTL   = 60 * time.Second
	otpTries = 5        // wrong guesses before the code is thrown away
	maxBody  = 64 << 20 // SaveAttachment carries a base64 image
	cookie   = "conveyor_session"
)

// ErrRemote is what the native-dialog bindings return on a headless server.
var ErrRemote = errors.New("not available on a remote backend; use the conveyor CLI on the server (e.g. `conveyor state export`)")

// Server is the HTTP face of one App. Target is the *ui.App (any, so tests can bind a small fake).
type Server struct {
	Target  any
	Home    string
	Assets  fs.FS  // the built UI (index.html at the root)
	Version string // a client that sends a different one is refused at login

	mu      sync.Mutex
	token   string                   // the one live session; "" before the first login
	streams map[chan []byte]struct{} // open /events streams of that session
}

// Host returns the ui.Host for an App served by s: events go to the connected client, native dialogs do not exist.
func (s *Server) Host() ui.Host {
	return ui.Host{
		Emit:     s.Emit,
		Raise:    func() {},
		Message:  func(string, bool) (bool, error) { return false, ErrRemote }, // clients show their own dialogs
		SaveFile: func(string, string) (string, error) { return "", ErrRemote },
		OpenFile: func(string) (string, error) { return "", ErrRemote },
	}
}

// Emit sends an event to every open stream.
// ponytail: a stream 1024 events behind is closed, not buffered without bound; EventSource reconnects and the
// client refetches, but terminal output emitted in the gap is lost until the tab is reopened. Add replay if that bites.
func (s *Server) Emit(event string, data ...any) {
	if data == nil {
		data = []any{}
	}
	b, err := json.Marshal(map[string]any{"name": event, "data": data})
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.streams {
		select {
		case ch <- b:
		default:
			delete(s.streams, ch)
			close(ch)
		}
	}
}

// Handler routes /login, /rpc/<Method>, /events, /attachments/ and the UI.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /rpc/{method}", s.rpc)
	mux.HandleFunc("GET /events", s.events)
	mux.Handle("GET /attachments/", core.AttachmentHandler(s.Home))
	mux.Handle("GET /", http.FileServerFS(s.Assets))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A page on another site can reach a loopback port through the browser. Refuse a Host that is not loopback
		// (DNS rebinding) and an Origin that is not this server (cross-site POST).
		if !Loopback(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != r.Host {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
		}
		if r.URL.Path != "/login" && !s.authed(r) {
			if r.Method == http.MethodGet && r.URL.Path == "/" {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store") // the same URL is the app once logged in
				io.WriteString(w, loginPage)
				return
			}
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// Loopback reports whether hostport names this machine's loopback interface; `conveyor serve` listens on no other.
func Loopback(hostport string) bool {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = hostport
	}
	ip := net.ParseIP(h)
	return h == "localhost" || ip != nil && ip.IsLoopback()
}

func (s *Server) authed(r *http.Request) bool {
	t := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if c, err := r.Cookie(cookie); err == nil {
		t = c.Value
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.token != "" && subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// login trades a one-time code for the session token. While another client is connected it answers
// 409 "busy" and leaves the code valid, so the client can ask "take over?" and retry with takeover.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OTP      string `json:"otp"`
		Takeover bool   `json:"takeover"`
		Version  string `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in); err != nil {
		reply(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !checkOTP(s.Home, in.OTP, time.Now()) {
		reply(w, http.StatusUnauthorized, map[string]string{"error": "wrong or expired code; run `conveyor otp` on the server for a new one"})
		return
	}
	if in.Version != "" && in.Version != s.Version { // after the code: the version is not for strangers
		reply(w, http.StatusConflict, map[string]string{"error": "version mismatch: the server runs " + s.Version})
		return
	}
	if len(s.streams) > 0 && !in.Takeover {
		reply(w, http.StatusConflict, map[string]string{"error": "busy"})
		return
	}
	os.Remove(otpPath(s.Home)) // single use
	taken, _ := json.Marshal(map[string]any{"name": "session:taken", "data": []any{}})
	for ch := range s.streams {
		select {
		case ch <- taken:
		default:
		}
		close(ch)
	}
	s.streams = map[chan []byte]struct{}{}
	b := make([]byte, 32)
	rand.Read(b)
	s.token = hex.EncodeToString(b)
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: s.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	reply(w, http.StatusOK, map[string]string{"token": s.token})
}

// rpc calls one bound method: the body is the JSON array of its arguments, the answer {"result": ...} or {"error": "..."}.
func (s *Server) rpc(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		reply(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
		return
	}
	res, err := call(s.Target, r.PathValue("method"), body)
	if err != nil {
		reply(w, http.StatusOK, map[string]string{"error": err.Error()})
		return
	}
	reply(w, http.StatusOK, map[string]any{"result": res})
}

var errType = reflect.TypeFor[error]()

// call invokes the exported method name of target with JSON-array args, the way Wails binds it:
// a trailing error return becomes the error, the other return (if any) the result.
func call(target any, name string, args []byte) (any, error) {
	m := reflect.ValueOf(target).MethodByName(name)
	if !m.IsValid() || name == "Startup" || name == "Shutdown" { // lifecycle, not for clients
		return nil, fmt.Errorf("unknown method %q", name)
	}
	var raw []json.RawMessage
	if len(args) > 0 {
		if err := json.Unmarshal(args, &raw); err != nil {
			return nil, fmt.Errorf("%s: arguments must be a JSON array: %w", name, err)
		}
	}
	t := m.Type()
	if len(raw) != t.NumIn() || t.IsVariadic() {
		return nil, fmt.Errorf("%s: want %d arguments, got %d", name, t.NumIn(), len(raw))
	}
	in := make([]reflect.Value, len(raw))
	for i := range raw {
		p := reflect.New(t.In(i))
		if err := json.Unmarshal(raw[i], p.Interface()); err != nil {
			return nil, fmt.Errorf("%s: argument %d: %w", name, i+1, err)
		}
		in[i] = p.Elem()
	}
	out := m.Call(in)
	if n := len(out); n > 0 && t.Out(n-1) == errType {
		if err, _ := out[n-1].Interface().(error); err != nil {
			return nil, err
		}
		out = out[:n-1]
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out[0].Interface(), nil
}

// events is the server-to-client stream (SSE): one `data: {"name","data"}` line per App event.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	ch := make(chan []byte, 1024)
	s.mu.Lock()
	if s.streams == nil {
		s.streams = map[chan []byte]struct{}{}
	}
	s.streams[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, ch) // a no-op when Emit or a takeover already closed it
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	fmt.Fprint(w, ": connected\n\n")
	rc.Flush()
	// A client that vanished without closing (laptop asleep, tunnel half-open) is only noticed on a write,
	// and until then it keeps the session "busy"; the ping is that write.
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			if rc.Flush() != nil {
				return
			}
		case b, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", b)
			if rc.Flush() != nil {
				return
			}
		}
	}
}

type otpFile struct {
	Hash    string    `json:"hash"`
	Expires time.Time `json:"expires"`
	Tries   int       `json:"tries"`
}

func otpPath(home string) string { return filepath.Join(home, "serve-otp.json") }

func otpHash(code string) string {
	h := sha256.Sum256([]byte(code))
	return hex.EncodeToString(h[:])
}

// NewOTP mints the one-time login code (8 digits, 60 s, single use) and stores its hash under home, replacing any earlier one.
func NewOTP(home string, now time.Time) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(100_000_000))
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%08d", n)
	b, _ := json.Marshal(otpFile{Hash: otpHash(code), Expires: now.Add(otpTTL)})
	return code, os.WriteFile(otpPath(home), b, 0o600)
}

// checkOTP reports whether code is the live one. It does not consume it (login does, once the session is granted);
// a wrong guess counts, and the code is dropped after otpTries of them or once expired.
func checkOTP(home, code string, now time.Time) bool {
	p := otpPath(home)
	b, err := os.ReadFile(p)
	var f otpFile
	if err != nil || json.Unmarshal(b, &f) != nil {
		return false
	}
	if now.After(f.Expires) {
		os.Remove(p)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(otpHash(code)), []byte(f.Hash)) == 1 {
		return true
	}
	if f.Tries++; f.Tries >= otpTries {
		os.Remove(p)
		return false
	}
	b, _ = json.Marshal(f)
	os.WriteFile(p, b, 0o600)
	return false
}

// loginPage is what a browser without a session gets at "/". The desktop client logs in from Go instead.
const loginPage = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Conveyor</title>
<style>body{font:16px system-ui;background:#1b2636;color:#e6e6e6;display:grid;place-items:center;height:100vh;margin:0}
form{display:grid;gap:12px;width:260px}input,button{font:inherit;padding:8px;border-radius:6px;border:1px solid #556}#e{color:#f88;min-height:1.2em}</style>
<form id="f"><b>Conveyor remote</b><label for="o">One-time code (run <code>conveyor otp</code> on the server)</label>
<input id="o" inputmode="numeric" autocomplete="one-time-code" autofocus required><button>Connect</button><div id="e" role="alert"></div></form>
<script>
f.onsubmit = async ev => {
  ev.preventDefault()
  const go = takeover => fetch('/login', {method: 'POST', body: JSON.stringify({otp: o.value.trim(), takeover})})
  let r = await go(false), j = await r.json()
  if (r.status === 409 && j.error === 'busy' && confirm('Another client is connected. Take over?')) { r = await go(true); j = await r.json() }
  if (r.ok) location.reload(); else e.textContent = j.error
}
</script>`
