package weblab

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParsePatch(t *testing.T) {
	good := []string{``, `{}`, `{"running":false}`, `{"pattern":"shift","keys":500,"rate":0.5,"capacity":200}`, `{"rate":200,"keys":1,"capacity":1}`}
	for _, s := range good {
		if _, err := ParsePatch([]byte(s)); err != nil {
			t.Errorf("%q rejected: %v", s, err)
		}
	}
	badBodies := []string{
		`nope`, `[]`, `null`, `{"pattern":"bogus"}`, `{"pattern":3}`, `{"keys":0}`, `{"keys":501}`, `{"keys":1.5}`,
		`{"rate":0.4}`, `{"rate":201}`, `{"rate":"x"}`, `{"capacity":0}`, `{"capacity":201}`,
		`{"running":"yes"}`, `{"nope":1}`,
	}
	for _, s := range badBodies {
		_, err := ParsePatch([]byte(s))
		if ce, ok := err.(*ConfigError); !ok || ce.Status != 400 {
			t.Errorf("%q: want 400, got %v", s, err)
		}
	}
}

func newTestServer(t *testing.T) (*Bridge, *httptest.Server) {
	t.Helper()
	b, err := New(Options{Capacity: 4, Keys: 20, Rate: 1, Pattern: "zipf", Index: []byte("hi")})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(b.Handler())
	t.Cleanup(func() { ts.Close(); b.Close() })
	return b, ts
}

func post(t *testing.T, ts *httptest.Server, path, body string, out any) int {
	t.Helper()
	resp, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestStepAndCmd(t *testing.T) {
	_, ts := newTestServer(t)
	var st State
	post(t, ts, "/api/config", `{"running":false}`, &st)
	sent := st.Sent
	if code := post(t, ts, "/api/step", "", &st); code != 200 || st.Sent != sent+1 {
		t.Fatalf("step: code %d sent %d (was %d)", code, st.Sent, sent)
	}
	if len(st.Sides) != 5 || st.Sides[0].Misses+st.Sides[0].Hits != st.Sent || st.Sides[1].Policy != "lfu" || st.Sides[4].Name != "arc" || st.Sides[0].Capacity != 4 {
		t.Fatalf("bad state %+v", st)
	}

	var rep map[string]string
	post(t, ts, "/api/cmd", `{"line":"SET zz 7","target":"lru"}`, &rep)
	if rep["lru"] != "OK" || len(rep) != 1 {
		t.Fatalf("set reply %v", rep)
	}
	post(t, ts, "/api/cmd", `{"line":"get zz","target":"both"}`, &rep)
	if rep["lru"] != "HIT 7" || !strings.HasPrefix(rep["lfu"], "MISS") {
		t.Fatalf("get reply %v", rep)
	}
	if code := post(t, ts, "/api/cmd", `{"line":"QUIT"}`, nil); code != 400 {
		t.Fatalf("QUIT code %d", code)
	}
	if code := post(t, ts, "/api/config", `{"capacity":9}`, &st); code != 200 || st.Capacity != 9 || st.Sent != 0 {
		t.Fatalf("capacity change: %d %+v", code, st)
	}
}

func TestRoutes(t *testing.T) {
	_, ts := newTestServer(t)
	resp, _ := http.Get(ts.URL + "/nope")
	if resp.StatusCode != 404 || resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("404 route: %d", resp.StatusCode)
	}
	if code := post(t, ts, "/api/state", "", nil); code != 405 {
		t.Fatalf("method: %d", code)
	}
	if code := post(t, ts, "/api/cmd", strings.Repeat("x", 5000), nil); code != 413 {
		t.Fatalf("big body: %d", code)
	}
}

func TestStepBurst(t *testing.T) {
	_, ts := newTestServer(t)
	var st State
	post(t, ts, "/api/config", `{"running":false}`, &st)
	post(t, ts, "/api/reset", "", &st)
	if code := post(t, ts, "/api/step", `{"n":250}`, &st); code != 200 || st.Sent != 250 {
		t.Fatalf("burst: code %d sent %d", code, st.Sent)
	}
	for _, s := range st.Sides {
		if s.Hits+s.Misses != 250 {
			t.Errorf("%s saw %d requests, want 250", s.Name, s.Hits+s.Misses)
		}
	}
	for _, bad := range []string{`{"n":-1}`, `{"n":5001}`, `{"n":"x"}`, `nope`} {
		if code := post(t, ts, "/api/step", bad, nil); code != 400 {
			t.Errorf("%s: code %d, want 400", bad, code)
		}
	}
}
