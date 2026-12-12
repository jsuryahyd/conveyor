package serve

import (
	"bufio"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type fake struct{}

func (fake) Add(a, b int) int              { return a + b }
func (fake) Fail(s string) (string, error) { return "", errors.New("no " + s) }
func (fake) Startup()                      {}

func post(t *testing.T, c *http.Client, url, body string) (int, string) {
	t.Helper()
	res, err := c.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b := new(strings.Builder)
	bufio.NewReader(res.Body).WriteTo(b)
	return res.StatusCode, strings.TrimSpace(b.String())
}

// One pass over the contract a client builds on: no session no access, OTP login (single use, counted guesses),
// rpc results and errors, events, and a second login taking the session over.
func TestServe(t *testing.T) {
	home := t.TempDir()
	s := &Server{Target: fake{}, Home: home, Version: "v1", Assets: fstest.MapFS{"index.html": {Data: []byte("the app")}}}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	client := func() *http.Client { j, _ := cookiejar.New(nil); return &http.Client{Jar: j} }
	a := client()

	if code, _ := post(t, a, ts.URL+"/rpc/Add", "[1,2]"); code != 401 {
		t.Fatalf("rpc without a session = %d, want 401", code)
	}
	if code, body := post(t, a, ts.URL+"/login", `{"otp":"00000000"}`); code != 401 {
		t.Fatalf("login without a minted code = %d %s", code, body)
	}
	otp, _ := NewOTP(home, time.Now())
	if code, body := post(t, a, ts.URL+"/login", `{"otp":"`+otp+`","version":"v0"}`); code != 409 || !strings.Contains(body, "version mismatch") {
		t.Fatalf("version mismatch = %d %s", code, body)
	}
	if code, body := post(t, a, ts.URL+"/login", `{"otp":"`+otp+`","version":"v1"}`); code != 200 {
		t.Fatalf("login = %d %s", code, body)
	}
	if code, _ := post(t, client(), ts.URL+"/login", `{"otp":"`+otp+`"}`); code != 401 {
		t.Fatalf("code reused = %d, want 401", code)
	}

	for body, want := range map[string]string{
		"/rpc/Add [1,2]":   `{"result":3}`,
		`/rpc/Fail ["x"]`:  `{"error":"no x"}`,
		"/rpc/Add [1]":     `{"error":"Add: want 2 arguments, got 1"}`,
		"/rpc/Startup []":  `{"error":"unknown method \"Startup\""}`,
		"/rpc/Missing []":  `{"error":"unknown method \"Missing\""}`,
		`/rpc/Add ["a",2]`: `{"error":"Add: argument 1: json: cannot unmarshal string into Go value of type int"}`,
	} {
		path, args, _ := strings.Cut(body, " ")
		if _, got := post(t, a, ts.URL+path, args); got != want {
			t.Errorf("%s = %s, want %s", body, got, want)
		}
	}

	// Cross-site and rebinding requests are refused even with the cookie.
	req, _ := http.NewRequest("POST", ts.URL+"/rpc/Add", strings.NewReader("[1,2]"))
	req.Header.Set("Origin", "https://evil.example")
	if res, _ := a.Do(req); res.StatusCode != 403 {
		t.Errorf("foreign origin = %d, want 403", res.StatusCode)
	}
	req, _ = http.NewRequest("GET", ts.URL+"/", nil)
	req.Host = "evil.example"
	if res, _ := a.Do(req); res.StatusCode != 403 {
		t.Errorf("foreign host = %d, want 403", res.StatusCode)
	}

	// Events reach the open stream.
	res, err := a.Get(ts.URL + "/events")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("events: %v %v", res, err)
	}
	defer res.Body.Close()
	lines := bufio.NewScanner(res.Body)
	next := func() string {
		for lines.Scan() {
			if l, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				return l
			}
		}
		return "<closed>"
	}
	for len(s.streams) == 0 { // the handler registers after the headers are out
		time.Sleep(time.Millisecond)
	}
	s.Emit("db:changed")
	if got := next(); got != `{"data":[],"name":"db:changed"}` {
		t.Fatalf("event = %s", got)
	}

	// A second client: busy while the first is connected (code stays valid), then takes over.
	b := client()
	otp, _ = NewOTP(home, time.Now())
	if code, body := post(t, b, ts.URL+"/login", `{"otp":"`+otp+`"}`); code != 409 || body != `{"error":"busy"}` {
		t.Fatalf("second login = %d %s, want 409 busy", code, body)
	}
	if code, body := post(t, b, ts.URL+"/login", `{"otp":"`+otp+`","takeover":true}`); code != 200 {
		t.Fatalf("takeover = %d %s", code, body)
	}
	if got := next(); got != `{"data":[],"name":"session:taken"}` {
		t.Errorf("old stream got %s, want session:taken", got)
	}
	if got := next(); got != "<closed>" {
		t.Errorf("old stream still open: %s", got)
	}
	if code, _ := post(t, a, ts.URL+"/rpc/Add", "[1,2]"); code != 401 {
		t.Errorf("old session after takeover = %d, want 401", code)
	}
	if _, got := post(t, b, ts.URL+"/rpc/Add", "[1,2]"); got != `{"result":3}` {
		t.Errorf("new session rpc = %s", got)
	}

	// Wrong guesses burn the code.
	otp, _ = NewOTP(home, time.Now())
	for range otpTries {
		post(t, client(), ts.URL+"/login", `{"otp":"nope"}`)
	}
	if code, _ := post(t, client(), ts.URL+"/login", `{"otp":"`+otp+`","takeover":true}`); code != 401 {
		t.Errorf("code after %d wrong guesses = %d, want 401", otpTries, code)
	}
	if otp, _ = NewOTP(home, time.Now().Add(-2*otpTTL)); checkOTP(home, otp, time.Now()) {
		t.Error("expired code accepted")
	}
}
