// Package gvisor contains the OCI backend used by the sandbox manager.
package gvisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kalandramo/lantai/internal/sandbox/manager"
)

var (
	ErrInvalidConfig      = errors.New("gvisor: invalid backend configuration")
	ErrUnsupportedNetwork = errors.New("gvisor: network policy cannot be provisioned")
	ErrInstanceExists     = errors.New("gvisor: instance already exists")
)

type Runtime interface {
	Run(context.Context, ...string) error
}
type commandRuntime struct{ path string }

func (r commandRuntime) Run(ctx context.Context, args ...string) error {
	// #nosec G204 -- runtime path is deployment configuration; lifecycle args are constructed by Backend.
	cmd := exec.CommandContext(ctx, r.path, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

type RootFSResolver interface {
	RootFS(context.Context, string) (string, error)
}
type Config struct {
	BundleRoot            string
	RuntimePath           string
	Runtime               Runtime
	Resolver              RootFSResolver
	ProcessArgs           []string
	ProxyNetworkNamespace string
}
type Backend struct {
	bundleRoot            string
	runtime               Runtime
	resolver              RootFSResolver
	processArgs           []string
	proxyNetworkNamespace string
	mu                    sync.Mutex
	instances             map[string]string
	creating              map[string]struct{}
}

func New(cfg Config) (*Backend, error) {
	if cfg.BundleRoot == "" || cfg.Resolver == nil {
		return nil, ErrInvalidConfig
	}
	rt := cfg.Runtime
	if rt == nil {
		path := cfg.RuntimePath
		if path == "" {
			path = "runsc"
		}
		rt = commandRuntime{path: path}
	}
	if len(cfg.ProcessArgs) == 0 {
		return nil, fmt.Errorf("%w: process arguments are required", ErrInvalidConfig)
	}
	args := append([]string(nil), cfg.ProcessArgs...)
	return &Backend{bundleRoot: cfg.BundleRoot, runtime: rt, resolver: cfg.Resolver, processArgs: args, proxyNetworkNamespace: cfg.ProxyNetworkNamespace, instances: make(map[string]string), creating: make(map[string]struct{})}, nil
}
func (b *Backend) Create(ctx context.Context, instance manager.Instance, spec manager.Spec) error {
	if instance.ID == "" || instance.TenantID == "" || spec.PluginDigest == "" {
		return ErrInvalidConfig
	}
	if spec.Limits.DiskBytes < 1 || spec.Limits.FileDescriptorLimit < 1 || spec.Limits.ProcessLimit < 1 || spec.Limits.CPUQuotaMicros < 1 || spec.Limits.MemoryBytes < 1 {
		return fmt.Errorf("%w: manager must normalize resource limits before backend creation", ErrInvalidConfig)
	}
	if spec.NetworkPolicy != manager.DenyAll && spec.NetworkPolicy != manager.EgressProxyOnly {
		return fmt.Errorf("%w: unsupported network policy %q", ErrInvalidConfig, spec.NetworkPolicy)
	}
	if spec.NetworkPolicy == manager.EgressProxyOnly && len(spec.AllowedHosts) == 0 {
		return fmt.Errorf("%w: proxy policy requires an explicit host allowlist", ErrInvalidConfig)
	}
	rootfs, err := b.resolver.RootFS(ctx, spec.PluginDigest)
	if err != nil {
		return fmt.Errorf("gvisor: resolve rootfs: %w", err)
	}
	rootfs, err = filepath.Abs(rootfs)
	if err != nil {
		return fmt.Errorf("gvisor: resolve rootfs path: %w", err)
	}
	st, err := os.Stat(rootfs)
	if err != nil || !st.IsDir() {
		if err == nil {
			err = ErrInvalidConfig
		}
		return fmt.Errorf("gvisor: rootfs is not a directory: %w", err)
	}
	if spec.NetworkPolicy == manager.EgressProxyOnly && b.proxyNetworkNamespace == "" {
		return ErrUnsupportedNetwork
	}
	key := runtimeID(instance.TenantID, instance.ID)
	b.mu.Lock()
	if _, exists := b.instances[key]; exists {
		b.mu.Unlock()
		return ErrInstanceExists
	}
	if _, exists := b.creating[key]; exists {
		b.mu.Unlock()
		return ErrInstanceExists
	}
	b.creating[key] = struct{}{}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.creating, key)
		b.mu.Unlock()
	}()
	bundle := filepath.Join(b.bundleRoot, key)
	if err := os.MkdirAll(bundle, 0700); err != nil {
		return fmt.Errorf("gvisor: create bundle: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(bundle)
		}
	}()
	cfg := ociConfig{OCIVersion: "1.0.2", Root: ociRoot{Path: rootfs, Readonly: true}, Process: ociProcess{Args: append([]string(nil), b.processArgs...), Cwd: "/", NoNewPrivileges: true, Rlimits: []ociRlimit{{Type: "RLIMIT_NOFILE", Hard: spec.Limits.FileDescriptorLimit, Soft: spec.Limits.FileDescriptorLimit}}}, Mounts: []ociMount{{Destination: "/tmp", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=1777", "size=" + strconv.FormatInt(spec.Limits.DiskBytes, 10)}}}, Linux: ociLinux{Namespaces: []ociNamespace{{Type: "mount"}, {Type: "pid"}, {Type: "ipc"}, {Type: "uts"}, {Type: "network"}}, Resources: limitsToOCI(spec.Limits)}}
	if spec.NetworkPolicy == manager.EgressProxyOnly {
		cfg.Linux.Namespaces[len(cfg.Linux.Namespaces)-1].Path = b.proxyNetworkNamespace
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("gvisor: encode OCI config: %w", err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "config.json"), data, 0600); err != nil {
		return fmt.Errorf("gvisor: write OCI config: %w", err)
	}
	args := []string{"-network=none", "create", "--bundle", bundle, key}
	if spec.NetworkPolicy == manager.EgressProxyOnly {
		args = []string{"create", "--bundle", bundle, key}
	}
	if err := b.runtime.Run(ctx, args...); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = b.runtime.Run(cleanupCtx, "delete", "--force", key)
		return fmt.Errorf("gvisor: create runtime: %w", err)
	}
	if err := b.runtime.Run(ctx, "start", key); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = b.runtime.Run(cleanupCtx, "delete", "--force", key)
		return fmt.Errorf("gvisor: start runtime: %w", err)
	}
	b.mu.Lock()
	b.instances[key] = bundle
	b.mu.Unlock()
	cleanup = false
	return nil
}
func (b *Backend) Destroy(ctx context.Context, instance manager.Instance) error {
	if instance.ID == "" || instance.TenantID == "" {
		return ErrInvalidConfig
	}
	key := runtimeID(instance.TenantID, instance.ID)
	killErr := b.runtime.Run(ctx, "kill", key, "KILL")
	deleteErr := b.runtime.Run(ctx, "delete", "--force", key)
	if deleteErr != nil {
		if killErr != nil && !strings.Contains(strings.ToLower(killErr.Error()), "not found") {
			return fmt.Errorf("gvisor: kill runtime: %w", killErr)
		}
		return fmt.Errorf("gvisor: delete runtime: %w", deleteErr)
	}
	b.mu.Lock()
	bundle := filepath.Join(b.bundleRoot, key)
	delete(b.instances, key)
	b.mu.Unlock()
	if bundle != "" {
		if err := os.RemoveAll(bundle); err != nil {
			return fmt.Errorf("gvisor: remove bundle: %w", err)
		}
	}
	return nil
}
func runtimeID(tenantID, instanceID string) string {
	sum := sha256.Sum256([]byte(tenantID + "\x00" + instanceID))
	return hex.EncodeToString(sum[:16])
}

type ociConfig struct {
	OCIVersion string     `json:"ociVersion"`
	Root       ociRoot    `json:"root"`
	Process    ociProcess `json:"process"`
	Mounts     []ociMount `json:"mounts,omitempty"`
	Linux      ociLinux   `json:"linux"`
}
type ociRoot struct {
	Path     string `json:"path"`
	Readonly bool   `json:"readonly"`
}
type ociProcess struct {
	Args            []string    `json:"args"`
	Cwd             string      `json:"cwd"`
	NoNewPrivileges bool        `json:"noNewPrivileges"`
	Rlimits         []ociRlimit `json:"rlimits,omitempty"`
}
type ociRlimit struct {
	Type string `json:"type"`
	Hard int64  `json:"hard"`
	Soft int64  `json:"soft"`
}
type ociMount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type"`
	Source      string   `json:"source"`
	Options     []string `json:"options"`
}
type ociLinux struct {
	Namespaces []ociNamespace `json:"namespaces"`
	Resources  ociResources   `json:"resources"`
}
type ociNamespace struct {
	Type string `json:"type"`
	Path string `json:"path,omitempty"`
}
type ociResources struct {
	Memory ociMemory `json:"memory"`
	CPU    ociCPU    `json:"cpu"`
	Pids   ociPids   `json:"pids"`
}
type ociMemory struct {
	Limit int64 `json:"limit"`
}
type ociCPU struct {
	Quota  int64  `json:"quota"`
	Period uint64 `json:"period"`
}
type ociPids struct {
	Limit int64 `json:"limit"`
}

func limitsToOCI(l manager.Limits) ociResources {
	quota, memory, pids := l.CPUQuotaMicros, l.MemoryBytes, l.ProcessLimit
	if quota < 1 {
		quota = 500000
	}
	if memory < 1 {
		memory = 256 << 20
	}
	if pids < 1 {
		pids = 32
	}
	// CPUQuotaMicros is expressed per second (0.5 core = 500,000µs/s).
	return ociResources{Memory: ociMemory{Limit: memory}, CPU: ociCPU{Quota: quota, Period: 1_000_000}, Pids: ociPids{Limit: pids}}
}

var _ manager.Backend = (*Backend)(nil)
