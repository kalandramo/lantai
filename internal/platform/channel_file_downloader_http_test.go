package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFeishuResourceDownloaderStreamsUnknownLengthAndProtectsFileKey(t *testing.T) {
	const token = "internal-token"
	const fileKey = "private key/&?"
	var gotMessageID, gotFileKey, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		gotMessageID = request.URL.Query().Get("message_id")
		gotFileKey = request.URL.Query().Get("file_key")
		gotAuth = request.Header.Get("x-lantai-resource-token")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, "file body")
	}))

	downloader, err := NewFeishuResourceDownloader(server.Listener.Addr().String(), token)
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	download, err := downloader.Download(context.Background(), ChannelFileDownloadRequest{MessageID: "message/1", FileKey: fileKey})
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(download.Body)
	_ = download.Body.Close()
	server.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(body) != "file body" || download.Size != -1 || download.MIME != "application/octet-stream" {
		t.Fatalf("unexpected download: size=%d mime=%q body=%q", download.Size, download.MIME, body)
	}
	if gotMessageID != "message/1" || gotFileKey != fileKey || gotAuth != token {
		t.Fatalf("unexpected resource request: message=%q file=%q auth=%q", gotMessageID, gotFileKey, gotAuth)
	}

	_, err = downloader.Download(context.Background(), ChannelFileDownloadRequest{MessageID: "message/1", FileKey: fileKey})
	if err == nil || strings.Contains(err.Error(), fileKey) {
		t.Fatalf("expected sanitized unavailable error, got %v", err)
	}
}

func TestFeishuResourceDownloaderRequiresLoopbackAndToken(t *testing.T) {
	if _, err := NewFeishuResourceDownloader("127.0.0.2:9093", "token"); err == nil {
		t.Fatal("expected non-loopback downloader address to be rejected")
	}
	if _, err := NewFeishuResourceDownloader("127.0.0.1:9093", ""); err == nil {
		t.Fatal("expected missing downloader token to be rejected")
	}
}
