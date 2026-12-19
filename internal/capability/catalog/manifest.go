package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var ErrInvalidManifest = errors.New("catalog: invalid capability manifest")

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9]*([.][a-z][a-z0-9_]*){1,3}$`)
var durationPattern = regexp.MustCompile(`^[0-9]+(ms|s|m|h|d)$`)

type Ref struct {
	Name    string
	Version int
}

func (r Ref) String() string { return fmt.Sprintf("%s@%d", r.Name, r.Version) }
func (r Ref) Valid() bool    { return namePattern.MatchString(r.Name) && r.Version > 0 }

func ParseRef(text string) (Ref, error) {
	name, version, ok := strings.Cut(text, "@")
	n, err := strconv.Atoi(version)
	r := Ref{Name: name, Version: n}
	if !ok || err != nil || !r.Valid() || strconv.Itoa(n) != version {
		return Ref{}, ErrInvalidManifest
	}
	return r, nil
}

type Provider struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type Compensation struct {
	Capability string                     `json:"capability"`
	InputMap   map[string]json.RawMessage `json:"input_map,omitempty"`
}

type RateLimit struct {
	PerTenantRPS int `json:"per_tenant_rps,omitempty"`
	PerRunCalls  int `json:"per_run_calls,omitempty"`
}

type Retry struct {
	RetryableErrors []string `json:"retryable_errors,omitempty"`
	MaxAttempts     int      `json:"max_attempts"`
	Backoff         string   `json:"backoff,omitempty"`
}

type Auth struct {
	SecretRef string `json:"secret_ref"`
}

// Manifest is the C6 wire representation. Parse freezes a validated copy;
// callers cannot change an already compiled capability through this value.
type Manifest struct {
	Name             string          `json:"name"`
	Version          int             `json:"version"`
	Kind             string          `json:"kind"`
	Summary          string          `json:"summary"`
	SideEffect       string          `json:"side_effect,omitempty"`
	InputSchema      json.RawMessage `json:"input_schema,omitempty"`
	OutputSchema     json.RawMessage `json:"output_schema,omitempty"`
	Idempotency      string          `json:"idempotency,omitempty"`
	Compensate       *Compensation   `json:"compensate,omitempty"`
	Risk             string          `json:"risk"`
	RequiresApproval bool            `json:"requires_approval,omitempty"`
	Retry            *Retry          `json:"retry,omitempty"`
	RateLimit        RateLimit       `json:"rate_limit,omitempty"`
	DataClassOut     string          `json:"data_class_out"`
	TimeoutMax       string          `json:"timeout_max"`
	Provider         Provider        `json:"provider"`
	Auth             *Auth           `json:"auth,omitempty"`
}

type Capability struct {
	manifest      Manifest
	raw           []byte
	timeout       time.Duration
	input, output *jsonschema.Schema
}

// Parse validates the registration boundary without fetching remote schemas.
// Compensation references/cycles are checked by ValidateSet at publication.
func Parse(raw []byte) (*Capability, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	for _, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("%w: null manifest field", ErrInvalidManifest)
		}
	}
	var m Manifest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return nil, ErrInvalidManifest
	}
	ref := Ref{Name: m.Name, Version: m.Version}
	if !ref.Valid() || m.Summary == "" || utf8.RuneCountInString(m.Summary) > 120 ||
		(m.Kind != "invoke" && m.Kind != "event") ||
		(m.Risk != "low" && m.Risk != "medium" && m.Risk != "high") ||
		(m.Provider.Type != "connector" && m.Provider.Type != "plugin" && m.Provider.Type != "builtin") || m.Provider.Ref == "" {
		return nil, ErrInvalidManifest
	}
	switch m.DataClassOut {
	case "public", "internal", "confidential", "restricted":
	default:
		return nil, ErrInvalidManifest
	}
	timeout, err := parseDuration(m.TimeoutMax)
	if err != nil || timeout <= 0 || m.RateLimit.PerTenantRPS < 0 || m.RateLimit.PerRunCalls < 0 || (m.Auth != nil && m.Auth.SecretRef == "") {
		return nil, ErrInvalidManifest
	}
	if m.Retry != nil && (m.Retry.MaxAttempts < 1 || (m.Retry.Backoff != "" && m.Retry.Backoff != "fixed" && m.Retry.Backoff != "exponential")) {
		return nil, ErrInvalidManifest
	}
	c := &Capability{manifest: m, raw: bytes.Clone(raw), timeout: timeout}
	if m.Kind == "event" {
		if m.SideEffect != "" || m.Compensate != nil || m.Idempotency != "" || len(m.InputSchema) != 0 || len(m.OutputSchema) != 0 {
			return nil, ErrInvalidManifest
		}
		return c, nil
	}
	if m.SideEffect != "none" && m.SideEffect != "query" && m.SideEffect != "command" {
		return nil, ErrInvalidManifest
	}
	if m.SideEffect == "command" {
		if m.Idempotency != "key" && m.Idempotency != "none" {
			return nil, ErrInvalidManifest
		}
		if m.Compensate == nil && (m.Risk == "low" || !m.RequiresApproval) {
			return nil, ErrInvalidManifest
		}
		if m.Idempotency == "none" && m.Retry != nil && m.Retry.MaxAttempts > 1 {
			return nil, ErrInvalidManifest
		}
	} else if m.Idempotency != "" || m.Compensate != nil {
		return nil, ErrInvalidManifest
	}
	if m.Compensate != nil {
		if _, err := ParseRef(m.Compensate.Capability); err != nil {
			return nil, err
		}
	}
	if c.input, err = compileSchema(m.InputSchema, "input"); err != nil {
		return nil, err
	}
	if c.output, err = compileSchema(m.OutputSchema, "output"); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Capability) Manifest() Manifest {
	var m Manifest
	// raw was successfully decoded by Parse and is never exposed.
	_ = json.Unmarshal(c.raw, &m)
	return m
}
func (c *Capability) Ref() Ref                                 { return Ref{Name: c.manifest.Name, Version: c.manifest.Version} }
func (c *Capability) Timeout() time.Duration                   { return c.timeout }
func (c *Capability) ValidateInput(raw json.RawMessage) error  { return validateJSON(c.input, raw) }
func (c *Capability) ValidateOutput(raw json.RawMessage) error { return validateJSON(c.output, raw) }

func validateJSON(schema *jsonschema.Schema, raw json.RawMessage) error {
	if schema == nil || !json.Valid(raw) {
		return errors.New("catalog: invalid JSON payload")
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return schema.Validate(v)
}

type localSchemasOnly struct{}

func (localSchemasOnly) Load(string) (any, error) {
	return nil, errors.New("catalog: external schema references are forbidden")
}

func compileSchema(raw json.RawMessage, kind string) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %s schema", ErrInvalidManifest, kind)
	}
	obj, ok := doc.(map[string]any)
	if !ok || obj["additionalProperties"] != false || obj["type"] != "object" {
		return nil, fmt.Errorf("%w: %s schema must be a closed object", ErrInvalidManifest, kind)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.UseLoader(localSchemasOnly{})
	compiler.AssertFormat()
	url := "urn:lantai:capability:" + kind
	if err := compiler.AddResource(url, doc); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	return schema, nil
}

func parseDuration(value string) (time.Duration, error) {
	if !durationPattern.MatchString(value) {
		return 0, ErrInvalidManifest
	}
	if strings.HasSuffix(value, "d") {
		days, err := strconv.ParseInt(strings.TrimSuffix(value, "d"), 10, 32)
		if err != nil || days < 1 || days > 106751 {
			return 0, ErrInvalidManifest
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	return time.ParseDuration(value)
}

// ValidateSet rejects missing compensators and cycles of any length. A version
// is a separate graph vertex; published versions cannot replace one another.
func ValidateSet(entries []*Capability) error {
	byRef := make(map[string]*Capability, len(entries))
	for _, c := range entries {
		if c == nil {
			return ErrInvalidManifest
		}
		key := c.Ref().String()
		if byRef[key] != nil {
			return fmt.Errorf("%w: duplicate %s", ErrInvalidManifest, key)
		}
		byRef[key] = c
	}
	visited, active := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(key string) error {
		if active[key] {
			return fmt.Errorf("%w: compensation cycle", ErrInvalidManifest)
		}
		if visited[key] {
			return nil
		}
		active[key] = true
		c := byRef[key]
		if comp := c.manifest.Compensate; comp != nil {
			target := byRef[comp.Capability]
			if target == nil || target.manifest.SideEffect != "command" {
				return fmt.Errorf("%w: missing command compensator %s", ErrInvalidManifest, comp.Capability)
			}
			if err := visit(comp.Capability); err != nil {
				return err
			}
		}
		delete(active, key)
		visited[key] = true
		return nil
	}
	for key := range byRef {
		if err := visit(key); err != nil {
			return err
		}
	}
	return nil
}
