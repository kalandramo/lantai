package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	eventsv1 "github.com/kalandramo/lantai/internal/channel/gateway/eventsv1"
	"google.golang.org/protobuf/encoding/protojson"
)

const channelFileEnvelopeVersion = 1

type channelFileDownloadInput struct {
	Index         int
	FileKey       string
	Filename      string
	MIME          string
	ExpectedBytes int64
}

type channelEventEnvelope struct {
	SchemaVersion int             `json:"schema_version"`
	Event         json.RawMessage `json:"event"`
	Attachments   []struct {
		Index         int    `json:"file_index"`
		FileKey       string `json:"file_key"`
		Filename      string `json:"filename"`
		MIME          string `json:"mime"`
		ExpectedBytes int64  `json:"expected_bytes"`
	} `json:"attachments"`
}

func decodeChannelIngressPayload(raw []byte) (*eventsv1.ChannelEvent, []channelFileDownloadInput, error) {
	var probe map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&probe); err != nil {
		return nil, nil, fmt.Errorf("invalid event JSON: %w", err)
	}
	if _, ok := probe["schema_version"]; !ok {
		event := new(eventsv1.ChannelEvent)
		if err := protojson.Unmarshal(raw, event); err != nil {
			return nil, nil, err
		}
		return event, nil, nil
	}
	var envelope channelEventEnvelope
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return nil, nil, fmt.Errorf("invalid channel event envelope: %w", err)
	}
	if envelope.SchemaVersion != channelFileEnvelopeVersion || len(envelope.Event) == 0 {
		return nil, nil, errors.New("unsupported channel event envelope")
	}
	event := new(eventsv1.ChannelEvent)
	if err := protojson.Unmarshal(envelope.Event, event); err != nil {
		return nil, nil, fmt.Errorf("invalid channel event in envelope: %w", err)
	}
	if len(envelope.Attachments) > 100 {
		return nil, nil, errors.New("too many channel attachments")
	}
	attachments := make([]channelFileDownloadInput, 0, len(envelope.Attachments))
	for _, attachment := range envelope.Attachments {
		if attachment.Index < 0 || attachment.Index != len(attachments) || attachment.FileKey == "" || len(attachment.FileKey) > 512 || attachment.ExpectedBytes < 0 {
			return nil, nil, errors.New("invalid channel attachment descriptor")
		}
		attachments = append(attachments, channelFileDownloadInput{
			Index: attachment.Index, FileKey: attachment.FileKey, Filename: attachment.Filename,
			MIME: attachment.MIME, ExpectedBytes: attachment.ExpectedBytes,
		})
	}
	if event.GetMessage() == nil || len(attachments) == 0 {
		return nil, nil, errors.New("attachment envelope requires a message with attachments")
	}
	return event, attachments, nil
}
