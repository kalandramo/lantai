package feishu

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebhookProxyRequiresLoopbackAndForwardsOnlyWebhookPath(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != WebhookPath || r.Method != http.MethodPost {
			t.Errorf("backend request = %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		_, _ = w.Write(body)
	}))
	defer backend.Close()

	proxy := NewWebhookProxy()
	if err := proxy.SetTarget("example.com:443"); err == nil {
		t.Fatal("accepted non-loopback backend")
	}
	backendAddress := strings.TrimPrefix(backend.URL, "http://127.0.0.1")
	if !strings.HasPrefix(backendAddress, ":") {
		t.Fatalf("unexpected test backend address %q", backendAddress)
	}
	if err := proxy.SetTarget("127.0.0.1" + backendAddress); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "http://gateway"+WebhookPath, strings.NewReader(`{"type":"url_verification"}`))
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Body.String() != `{"type":"url_verification"}` {
		t.Fatalf("forward response = %d %q", recorder.Code, recorder.Body.String())
	}

	for _, path := range []string{"/other", WebhookPath} {
		method := http.MethodPost
		if path == WebhookPath {
			method = http.MethodGet
		}
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, httptest.NewRequest(method, "http://gateway"+path, nil))
		want := http.StatusNotFound
		if path == WebhookPath {
			want = http.StatusMethodNotAllowed
		}
		if recorder.Code != want {
			t.Fatalf("%s %s = %d, want %d", method, path, recorder.Code, want)
		}
	}
}

func TestWebhookProxyReturnsUnavailableWithoutAdapter(t *testing.T) {
	proxy := NewWebhookProxy()
	recorder := httptest.NewRecorder()
	proxy.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "http://gateway"+WebhookPath, nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
	}
}
