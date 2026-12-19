package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type FeishuResourceDownloader struct {
	client  *http.Client
	baseURL string
	token   string
}

func NewFeishuResourceDownloader(address, token string) (*FeishuResourceDownloader, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		address = "127.0.0.1:9093"
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || (host != "127.0.0.1" && host != "localhost") {
		return nil, errors.New("platform: Feishu resource downloader requires a loopback address")
	}
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("platform: Feishu resource downloader token is required")
	}
	return &FeishuResourceDownloader{
		client:  &http.Client{Timeout: 90 * time.Second},
		baseURL: "http://" + address + "/internal/feishu/files",
		token:   token,
	}, nil
}

func (d *FeishuResourceDownloader) Download(ctx context.Context, request ChannelFileDownloadRequest) (ChannelFileDownload, error) {
	if d == nil || d.client == nil || request.MessageID == "" || request.FileKey == "" {
		return ChannelFileDownload{}, errors.New("platform: invalid Feishu resource request")
	}
	parsed, err := url.Parse(d.baseURL)
	if err != nil {
		return ChannelFileDownload{}, errors.New("feishu resource request failed")
	}
	query := parsed.Query()
	query.Set("message_id", request.MessageID)
	query.Set("file_key", request.FileKey)
	parsed.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return ChannelFileDownload{}, err
	}
	req.Header.Set("x-lantai-resource-token", d.token)
	resp, err := d.client.Do(req)
	if err != nil {
		return ChannelFileDownload{}, errors.New("feishu resource endpoint is unavailable")
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return ChannelFileDownload{}, fmt.Errorf("feishu resource endpoint returned HTTP %s", resp.Status)
	}
	if resp.ContentLength > maxChannelFileBytes {
		_ = resp.Body.Close()
		return ChannelFileDownload{}, errors.New("feishu resource exceeds the configured size limit")
	}
	return ChannelFileDownload{Body: resp.Body, Size: resp.ContentLength, MIME: resp.Header.Get("Content-Type")}, nil
}
