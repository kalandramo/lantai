package platform

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kalandramo/lantai/internal/execctx"
)

type staticChannelSecretResolver map[string]string

func (r staticChannelSecretResolver) Resolve(_ context.Context, ref string) (string, error) {
	return r[ref], nil
}

func TestChannelS3ObjectStoreUploadsUnknownLengthBodyThroughBaldClient(t *testing.T) {
	var gotMethod, gotPath, gotContentType string
	var gotBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		gotMethod, gotPath, gotContentType = request.Method, request.URL.Path, request.Header.Get("Content-Type")
		var err error
		gotBody, err = io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, "read body", http.StatusInternalServerError)
			return
		}
		w.Header().Set("ETag", "\"etag\"")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store, err := NewChannelS3ObjectStore(ChannelS3ObjectStoreConfig{
		Endpoint: server.URL, Region: "us-east-1", Bucket: "attachments", ForcePathStyle: true,
		AccessKeySecretRef: "s3/access", SecretKeySecretRef: "s3/secret", EncryptionKey: "kms-test",
		Secrets: staticChannelSecretResolver{"s3/access": "access-key", "s3/secret": "secret-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: "123e4567-e89b-12d3-a456-426614174000", WorkspaceID: "123e4567-e89b-12d3-a456-426614174001", Principal: execctx.Principal{ID: "123e4567-e89b-12d3-a456-426614174002", Kind: execctx.PrincipalService}, TraceID: "channel-s3-test", PolicyVer: "test-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	object, err := store.Put(execctx.MustInject(context.Background(), ec), "channel/key", "text/plain", nonSeekableReader{reader: strings.NewReader("attachment body")}, -1)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/attachments/channel/key" || gotContentType != "text/plain" || string(gotBody) != "attachment body" {
		t.Fatalf("unexpected S3 request: method=%q path=%q content_type=%q body=%q", gotMethod, gotPath, gotContentType, gotBody)
	}
	if object.ObjectID != "channel/key" || object.URI != server.URL+"/attachments/channel/key" || object.EncryptionKey != "kms-test" {
		t.Fatalf("unexpected object reference: %+v", object)
	}
	if strings.Contains(object.URI, "access-key") || strings.Contains(object.URI, "secret-key") {
		t.Fatal("object reference leaked storage credentials")
	}
}

func TestChannelS3ObjectStoreRejectsRemotePlaintextEndpoint(t *testing.T) {
	_, err := NewChannelS3ObjectStore(ChannelS3ObjectStoreConfig{
		Endpoint: "http://storage.example.invalid", Bucket: "attachments",
		AccessKeySecretRef: "s3/access", SecretKeySecretRef: "s3/secret",
		Secrets: staticChannelSecretResolver{"s3/access": "access-key", "s3/secret": "secret-key"},
	})
	if err == nil || !strings.Contains(err.Error(), "non-TLS") {
		t.Fatalf("expected remote plaintext endpoint rejection, got %v", err)
	}
}

func TestChannelS3ObjectStoreRejectsEmptyResolvedCredentials(t *testing.T) {
	store, err := NewChannelS3ObjectStore(ChannelS3ObjectStoreConfig{
		Endpoint: "http://127.0.0.1:9000", Bucket: "attachments",
		AccessKeySecretRef: "s3/access", SecretKeySecretRef: "s3/secret",
		Secrets: staticChannelSecretResolver{"s3/access": "", "s3/secret": "secret-key"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ec := execctx.ExecContext{TenantID: "123e4567-e89b-12d3-a456-426614174000", WorkspaceID: "123e4567-e89b-12d3-a456-426614174001", Principal: execctx.Principal{ID: "123e4567-e89b-12d3-a456-426614174002", Kind: execctx.PrincipalService}, TraceID: "channel-s3-empty-credentials", PolicyVer: "test-policy", DataClass: execctx.DataClassInternal, Deadline: time.Now().Add(time.Minute)}
	_, err = store.Put(execctx.MustInject(context.Background(), ec), "channel/key", "text/plain", strings.NewReader("body"), 4)
	if err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("expected empty credential rejection, got %v", err)
	}
}

type nonSeekableReader struct{ reader io.Reader }

func (r nonSeekableReader) Read(p []byte) (int, error) { return r.reader.Read(p) }
