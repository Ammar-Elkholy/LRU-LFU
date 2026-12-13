package weblab

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const maxBody = 4096

// Handler returns the HTTP routes.
func (b *Bridge) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", method("GET", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "impl": "go"})
	}))
	mux.HandleFunc("/api/state", method("GET", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, b.State())
	}))
	mux.HandleFunc("/api/config", method("POST", b.handleConfig))
	mux.HandleFunc("/api/step", method("POST", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, b.Step())
	}))
	mux.HandleFunc("/api/cmd", method("POST", b.handleCmd))
	mux.HandleFunc("/api/reset", method("POST", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, b.Reset())
	}))
	mux.HandleFunc("/api/events", method("GET", b.handleEvents))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeErr(w, 404, "not found")
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			writeErr(w, 405, "method not allowed")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b.opts.Index)
	})
	return recoverer(mux)
}

// method rejects other HTTP methods with a JSON 405.
func method(m string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != m {
			w.Header().Set("Allow", m)
			writeErr(w, 405, "method not allowed")
			return
		}
		h(w, r)
	}
}

// recoverer turns a handler panic into a 500 instead of a dead connection.
func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				writeErr(w, 500, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// readBody reads at most 4 KB; it answers 413 itself and returns false if too big.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeErr(w, 413, "request body too large (max 4 KB)")
		return nil, false
	}
	return body, true
}

func (b *Bridge) handleConfig(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	p, err := ParsePatch(body)
	if err == nil {
		var st State
		if st, err = b.Configure(p); err == nil {
			writeJSON(w, 200, st)
			return
		}
	}
	ce := err.(*ConfigError)
	writeErr(w, ce.Status, ce.Msg)
}

func (b *Bridge) handleCmd(w http.ResponseWriter, r *http.Request) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var req struct {
		Line   string `json:"line"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeErr(w, 400, "body must be {\"line\":...,\"target\":...}")
		return
	}
	line := strings.TrimSpace(req.Line)
	switch {
	case line == "":
		writeErr(w, 400, "line is empty")
		return
	case strings.ContainsAny(line, "\r\n"):
		writeErr(w, 400, "line must be a single line")
		return
	}
	// These two would break the bridge's own connections.
	if verb := strings.ToUpper(strings.Fields(line)[0]); verb == "QUIT" || verb == "SUBSCRIBE" {
		writeErr(w, 400, verb+" is not allowed here")
		return
	}
	switch req.Target {
	case "":
		req.Target = "both"
	case "both", "lru", "lfu":
	default:
		writeErr(w, 400, "target must be both, lru or lfu")
		return
	}
	writeJSON(w, 200, b.Cmd(line, req.Target))
}
