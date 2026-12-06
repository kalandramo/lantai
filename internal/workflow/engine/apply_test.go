package engine

import (
	"encoding/hex"
	"errors"
	"math"
	"testing"

	"github.com/kalandramo/lantai/internal/workflow/interpreter"
)

func TestDBRunStateCoversAllStatuses(t *testing.T) {
	want := map[interpreter.Status]string{
		interpreter.StatusPending:   "Pending",
		interpreter.StatusRunning:   "Running",
		interpreter.StatusWaiting:   "Waiting",
		interpreter.StatusSucceeded: "Succeeded",
		interpreter.StatusFailed:    "Failed",
		interpreter.StatusCancelled: "Cancelled",
	}
	for s, w := range want {
		if got := dbRunState(s); got != w {
			t.Fatalf("%s 应映射为 %s，实际 %s", s, w, got)
		}
	}
}

func TestDBNodeState(t *testing.T) {
	if dbNodeState("succeeded") != "Succeeded" || dbNodeState("failed") != "Failed" {
		t.Fatal("节点状态映射错误")
	}
}

func TestDerivedUUIDIsStableAndVersioned(t *testing.T) {
	a := derivedUUID("x")
	b := derivedUUID("x")
	if a != b {
		t.Fatal("同名应派生同一个 uuid")
	}
	if derivedUUID("y") == a {
		t.Fatal("不同名不应碰撞")
	}
	if a[6]&0xf0 != 0x80 {
		t.Fatalf("version 位应为 8，实际 %x", a[6]>>4)
	}
	if a[8]&0xc0 != 0x80 {
		t.Fatalf("variant 位应为 RFC4122，实际 %x", a[8])
	}
}

func TestOutboxUUIDSeparatesIndex(t *testing.T) {
	// 同一次转换的两条 outbox 必须拿到不同主键，否则会被 ON CONFLICT 吞掉。
	if outboxUUID("r1", 5, 0) == outboxUUID("r1", 5, 1) {
		t.Fatal("同一事件内的多条 outbox 不应共用主键")
	}
	first := outboxUUID("r1", 5, 0)
	again := outboxUUID("r1", 5, 0)
	if first != again {
		t.Fatal("outbox uuid 应可重放")
	}
}

func TestTimerAndTaskUUIDNamespacesDoNotCollide(t *testing.T) {
	// 两类 id 可能恰好拿到同样的字符串，前缀必须把它们分开。
	if timerUUID("a") == humanTaskUUID("a") {
		t.Fatal("定时器与人工任务命名空间应隔离")
	}
	if taskUUID("r", "n", 1) == taskUUID("r", "n", 2) {
		t.Fatal("不同 attempt 应是不同任务行")
	}
}

func TestChainHashIsDeterministicAndOrderSensitive(t *testing.T) {
	zero := make([]byte, 32)
	h1 := chainHash(zero, 1, "run.started", []byte(`{}`))
	h2 := chainHash(zero, 1, "run.started", []byte(`{}`))
	if hex.EncodeToString(h1) != hex.EncodeToString(h2) {
		t.Fatal("哈希链不确定")
	}
	if hex.EncodeToString(chainHash(h1, 2, "run.started", []byte(`{}`))) == hex.EncodeToString(h1) {
		t.Fatal("prev_hash 必须参与计算")
	}
	if hex.EncodeToString(chainHash(zero, 2, "run.started", []byte(`{}`))) == hex.EncodeToString(h1) {
		t.Fatal("seq 必须参与计算")
	}
	if hex.EncodeToString(chainHash(zero, 1, "node.succeeded", []byte(`{}`))) == hex.EncodeToString(h1) {
		t.Fatal("type 必须参与计算")
	}
	if hex.EncodeToString(chainHash(zero, 1, "run.started", []byte(`{"a":1}`))) == hex.EncodeToString(h1) {
		t.Fatal("payload 必须参与计算")
	}
}

func TestAttempt32Bounds(t *testing.T) {
	if v, err := attempt32(3); err != nil || v != 3 {
		t.Fatalf("正常值应直通: v=%d err=%v", v, err)
	}
	if _, err := attempt32(-1); !errors.Is(err, ErrBadAttempt) {
		t.Fatalf("负数应拒绝，实际 %v", err)
	}
	if _, err := attempt32(math.MaxInt32 + 1); !errors.Is(err, ErrBadAttempt) {
		t.Fatalf("超过 int32 应拒绝，实际 %v", err)
	}
}
