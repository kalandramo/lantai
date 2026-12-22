package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFeishuLongConnectionComponentRestartsAdapterAfterCrash(t *testing.T) {
	root := t.TempDir()
	entrypoint := filepath.Join(root, "sdk/typescript/channel/feishu/main.ts")
	if err := os.MkdirAll(filepath.Dir(entrypoint), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entrypoint, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	countPath := filepath.Join(root, "starts")
	helperPath := filepath.Join(root, "fake-deno")
	helper := fmt.Sprintf("#!/bin/sh\nexec %q -test.v -test.run='^TestFeishuAdapterHelperProcess$'\n", os.Args[0])
	if err := os.WriteFile(helperPath, []byte(helper), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("LANTAI_FEISHU_TRANSPORT", "long_connection")
	t.Setenv("LANTAI_TEST_FEISHU_ADAPTER_HELPER", "1")
	t.Setenv("LANTAI_TEST_FEISHU_ADAPTER_STARTS", countPath)
	failures := make(chan error, 2)
	component := NewFeishuLongConnectionComponent(FeishuLongConnectionConfig{
		DenoPath: helperPath,
		RootDir:  root,
		OnFailure: func(err error) {
			failures <- err
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := component.Start(ctx); err != nil {
		t.Fatalf("start adapter component: %v", err)
	}
	cancel() // The adapter lifetime belongs to Dispose, not the Start hook context.
	select {
	case err := <-failures:
		if err == nil || !strings.Contains(err.Error(), "exit status") {
			t.Fatalf("unexpected adapter failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("component did not report the simulated adapter crash")
	}

	deadline := time.Now().Add(6 * time.Second)
	starts := 0
	for time.Now().Before(deadline) {
		contents, readErr := os.ReadFile(countPath)
		if readErr == nil {
			count, parseErr := strconv.Atoi(strings.TrimSpace(string(contents)))
			if parseErr == nil {
				starts = count
			}
			if starts == 2 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if starts != 2 {
		contents, readErr := os.ReadFile(countPath)
		if readErr != nil {
			t.Fatalf("read adapter start count: %v", readErr)
		}
		t.Fatalf("adapter starts = %q, want 2", contents)
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	if err := component.Dispose(stopCtx); err != nil {
		t.Fatalf("dispose adapter component: %v", err)
	}
	contents, err := os.ReadFile(countPath)
	if err != nil {
		t.Fatalf("read adapter start count after stop: %v", err)
	}
	if got, err := strconv.Atoi(strings.TrimSpace(string(contents))); err != nil || got != 2 {
		t.Fatalf("adapter restarted after disposal: starts=%q err=%v", contents, err)
	}
}

func TestFeishuAdapterHelperProcess(t *testing.T) {
	if os.Getenv("LANTAI_TEST_FEISHU_ADAPTER_HELPER") != "1" {
		return
	}
	countPath := os.Getenv("LANTAI_TEST_FEISHU_ADAPTER_STARTS")
	contents, _ := os.ReadFile(countPath)
	attempt := 1
	if strings.TrimSpace(string(contents)) != "" {
		last, err := strconv.Atoi(strings.TrimSpace(string(contents)))
		if err != nil {
			t.Fatalf("read previous start count: %v", err)
		}
		attempt = last + 1
	}
	if err := os.WriteFile(countPath, []byte(strconv.Itoa(attempt)), 0o600); err != nil {
		t.Fatalf("write start count: %v", err)
	}
	fmt.Println(feishuAdapterReadyLine)
	if attempt == 1 {
		time.Sleep(100 * time.Millisecond)
		os.Exit(23)
	}
	select {}
}

func TestFeishuAdapterEnvironmentOmitsEmptyOptionalSecrets(t *testing.T) {
	t.Setenv("LANTAI_FEISHU_ENCRYPT_KEY", "")
	for _, value := range feishuAdapterEnvironment() {
		if strings.HasPrefix(value, "LANTAI_FEISHU_ENCRYPT_KEY=") {
			t.Fatal("empty optional encryption key was forwarded to the adapter")
		}
	}
}
