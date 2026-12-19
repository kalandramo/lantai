package feishu

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const WebhookPath = "/channels/feishu/events"

// WebhookProxy exposes the Feishu callback path through the bald-managed HTTP
// face and forwards requests only to the loopback Deno adapter.
type WebhookProxy struct {
	target atomic.Pointer[webhookProxyTarget]
}

type webhookProxyTarget struct {
	proxy     *httputil.ReverseProxy
	transport *http.Transport
}

func NewWebhookProxy() *WebhookProxy { return new(WebhookProxy) }

func (p *WebhookProxy) SetTarget(address string) error {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("feishu: invalid webhook adapter address")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("feishu: invalid webhook adapter port")
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return errors.New("feishu: webhook adapter must listen on loopback")
	}
	targetURL := &url.URL{Scheme: "http", Host: net.JoinHostPort(host, portText)}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: 3 * time.Second,
	}
	proxy := httputil.NewSingleHostReverseProxy(targetURL)
	proxy.Transport = transport
	proxy.ErrorHandler = func(writer http.ResponseWriter, _ *http.Request, _ error) {
		writeWebhookError(writer, http.StatusServiceUnavailable, "adapter_unavailable")
	}
	previous := p.target.Swap(&webhookProxyTarget{proxy: proxy, transport: transport})
	if previous != nil {
		previous.transport.CloseIdleConnections()
	}
	return nil
}

func (p *WebhookProxy) Clear() {
	previous := p.target.Swap(nil)
	if previous != nil {
		previous.transport.CloseIdleConnections()
	}
}

func (p *WebhookProxy) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != WebhookPath {
		http.NotFound(writer, request)
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writeWebhookError(writer, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	target := p.target.Load()
	if target == nil {
		writeWebhookError(writer, http.StatusServiceUnavailable, "adapter_not_ready")
		return
	}
	target.proxy.ServeHTTP(writer, request)
}

func writeWebhookError(writer http.ResponseWriter, status int, code string) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(struct {
		Code string `json:"code"`
	}{Code: code})
}

var _ http.Handler = (*WebhookProxy)(nil)
