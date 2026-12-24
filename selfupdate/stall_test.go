package selfupdate

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGiveUpStalled(t *testing.T) {
	for _, tt := range []struct {
		name  string
		serve func(w http.ResponseWriter, r *http.Request)
		want  string // the body
		err   string
	}{
		{"quick", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "all") }, "all", ""},
		{"slow, but going on", func(w http.ResponseWriter, _ *http.Request) {
			for range 6 {
				io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				time.Sleep(100 * time.Millisecond)
			}
		}, "xxxxxx", ""},
		{"slow to start", func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
			w.(http.Flusher).Flush()
			time.Sleep(200 * time.Millisecond)
			io.WriteString(w, "x")
		}, "x", ""},
		{"no response", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, "", "no data for 300ms"},
		{"half a body", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "half")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, "half", "no data for 300ms"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := httptest.NewServer(http.HandlerFunc(tt.serve))
			defer s.Close()
			client := &http.Client{Transport: GiveUpStalled(http.DefaultTransport, 300*time.Millisecond)}
			var b []byte
			resp, err := client.Get(s.URL)
			if err == nil {
				b, err = io.ReadAll(resp.Body)
				resp.Body.Close()
			}
			if string(b) != tt.want || (err == nil) != (tt.err == "") || err != nil && !strings.Contains(err.Error(), tt.err) {
				t.Errorf("got %q, %v", b, err)
			}
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://192.0.2.1/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewHTTPClient(nil, true).Do(req); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
