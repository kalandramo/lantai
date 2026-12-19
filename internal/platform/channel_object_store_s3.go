package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	balds3 "github.com/kalandramo/bald/oss/s3"
	"github.com/kalandramo/lantai/internal/execctx"
)

// ChannelSecretResolver resolves a tenant-scoped secret reference. The
// resolver owns the backing secret system; this package never accepts raw
// credentials from application configuration.
type ChannelSecretResolver interface {
	Resolve(context.Context, string) (string, error)
}

type ChannelS3ObjectStoreConfig struct {
	Endpoint              string
	Region                string
	Bucket                string
	AccessKeySecretRef    string
	SecretKeySecretRef    string
	SessionTokenSecretRef string
	Secrets               ChannelSecretResolver
	UseSSL                bool
	ForcePathStyle        bool
	EncryptionKey         string
}

type channelS3ObjectStore struct {
	cfg ChannelS3ObjectStoreConfig
}

func NewChannelS3ObjectStore(cfg ChannelS3ObjectStoreConfig) (ChannelObjectStore, error) {
	if strings.TrimSpace(cfg.Bucket) == "" || strings.TrimSpace(cfg.AccessKeySecretRef) == "" || strings.TrimSpace(cfg.SecretKeySecretRef) == "" || cfg.Secrets == nil {
		return nil, errors.New("platform: object store bucket, secret references, and resolver are required")
	}
	if err := validateChannelS3Endpoint(cfg.Endpoint, cfg.UseSSL); err != nil {
		return nil, err
	}
	return &channelS3ObjectStore{cfg: cfg}, nil
}

func (s *channelS3ObjectStore) Put(ctx context.Context, key, contentType string, body io.Reader, size int64) (ChannelObject, error) {
	if s == nil || key == "" || body == nil || size < -1 {
		return ChannelObject{}, errors.New("platform: invalid object store put")
	}
	ec, err := execctx.FromContext(ctx)
	if err != nil {
		return ChannelObject{}, err
	}
	accessKey, err := s.cfg.Secrets.Resolve(ctx, s.cfg.AccessKeySecretRef)
	if err != nil {
		return ChannelObject{}, fmt.Errorf("platform: resolve object store access key: %w", err)
	}
	secretKey, err := s.cfg.Secrets.Resolve(ctx, s.cfg.SecretKeySecretRef)
	if err != nil {
		return ChannelObject{}, fmt.Errorf("platform: resolve object store secret key: %w", err)
	}
	if strings.TrimSpace(accessKey) == "" || strings.TrimSpace(secretKey) == "" {
		return ChannelObject{}, errors.New("platform: object store credentials are unavailable")
	}
	sessionToken := ""
	if ref := strings.TrimSpace(s.cfg.SessionTokenSecretRef); ref != "" {
		sessionToken, err = s.cfg.Secrets.Resolve(ctx, ref)
		if err != nil {
			return ChannelObject{}, fmt.Errorf("platform: resolve object store session token: %w", err)
		}
	}
	storage, err := balds3.NewStorage(&balds3.Config{
		Endpoint: s.cfg.Endpoint, Region: s.cfg.Region, Bucket: s.cfg.Bucket,
		AccessKey: accessKey, SecretKey: secretKey, Token: sessionToken,
		UseSsl: s.cfg.UseSSL, ForcePathStyle: s.cfg.ForcePathStyle,
	})
	if err != nil {
		return ChannelObject{}, fmt.Errorf("platform: initialize S3 object store for tenant %s: %w", ec.TenantID, err)
	}
	input := &awss3.PutObjectInput{Bucket: aws.String(storage.Bucket()), Key: aws.String(key), Body: body}
	if channelS3EndpointUsesHTTP(s.cfg.Endpoint, s.cfg.UseSSL) {
		// SigV4 over a local HTTP-compatible endpoint requires a seekable body
		// for its payload hash. Bound the development-only buffer to the same
		// maximum accepted by ChannelFileWorker.
		data, readErr := io.ReadAll(io.LimitReader(body, maxChannelFileBytes+1))
		if readErr != nil {
			return ChannelObject{}, fmt.Errorf("platform: read bounded local object body: %w", readErr)
		}
		if int64(len(data)) > maxChannelFileBytes || (size >= 0 && int64(len(data)) != size) {
			return ChannelObject{}, errors.New("platform: local object body size is invalid")
		}
		size = int64(len(data))
		input.Body = bytes.NewReader(data)
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	if size >= 0 {
		input.ContentLength = aws.Int64(size)
	}
	if _, err := storage.SDK().PutObject(ctx, input, func(options *awss3.Options) {
		// The worker computes SHA-256 while reading the source stream. Avoid the
		// SDK's optional preflight CRC32 pass, which requires rewinding that
		// stream on non-TLS loopback-compatible endpoints.
		options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	}); err != nil {
		return ChannelObject{}, fmt.Errorf("platform: put object: %w", err)
	}
	prefix := channelObjectStoreURIPrefix(s.cfg)
	return ChannelObject{ObjectID: key, URI: prefix + key, EncryptionKey: s.cfg.EncryptionKey}, nil
}

func validateChannelS3Endpoint(endpoint string, useSSL bool) error {
	if strings.TrimSpace(endpoint) == "" {
		return nil
	}
	parsed, err := parseChannelS3Endpoint(endpoint, useSSL)
	if err != nil {
		return errors.New("platform: object store endpoint is invalid")
	}
	if parsed.Scheme == "https" {
		return nil
	}
	host := strings.Trim(parsed.Hostname(), "[]")
	ip := net.ParseIP(host)
	if strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback()) {
		return nil
	}
	return errors.New("platform: non-TLS object store endpoint must be loopback")
}

func channelS3EndpointUsesHTTP(endpoint string, useSSL bool) bool {
	parsed, err := parseChannelS3Endpoint(endpoint, useSSL)
	return err == nil && parsed.Scheme == "http"
}

func parseChannelS3Endpoint(endpoint string, useSSL bool) (*url.URL, error) {
	endpoint = strings.TrimSpace(endpoint)
	if !strings.Contains(endpoint, "://") {
		scheme := "http"
		if useSSL {
			scheme = "https"
		}
		endpoint = scheme + "://" + endpoint
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("invalid endpoint")
	}
	return parsed, nil
}

func channelObjectStoreURIPrefix(cfg ChannelS3ObjectStoreConfig) string {
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		return "s3://" + cfg.Bucket + "/"
	}
	if parsed, err := parseChannelS3Endpoint(endpoint, cfg.UseSSL); err == nil {
		return strings.TrimSuffix(parsed.String(), "/") + "/" + cfg.Bucket + "/"
	}
	return strings.TrimSuffix(endpoint, "/") + "/" + cfg.Bucket + "/"
}
