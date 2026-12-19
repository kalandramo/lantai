package engine

import (
	"crypto/sha256"
	"strconv"
)

// 解释器只产出确定性字符串键（CR-14），数据库主键是 uuid。
// 本文件是两者之间唯一的映射点。
//
// 派生方式：UUIDv8（RFC 9562 §5.8，自定义布局），取 sha256(namespace ‖ name)
// 的前 16 字节，按规范写入 version=8 与 variant=RFC4122。
//
// 用 sha256 而不是 UUIDv5 的 sha1：sha1 会被安全扫描标记为弱哈希，
// 而这里只需要"同名必同值、不同名极难碰撞"，sha256 完全够用且无争议。
// 用手写派生而不是 github.com/google/uuid：避免为 15 行逻辑新增外部模块依赖，
// 新增外部模块要同步 go.mod 与 contract-check 的零差异断言，代价不成比例。
//
// 名称里的整数一律用十进制字符串编码：run_id 是 uuid、node_id 不含冒号，
// 所以 ":" 分隔不会产生歧义，也避免了 int→uint64 的无检查转换。

// uuidNamespace 是 lantai 工作流引擎的固定命名空间。
// 改动它会让所有派生 uuid 变化，等价于一次全量数据迁移，属 A5 L3。
var uuidNamespace = [16]byte{
	0x6c, 0x61, 0x6e, 0x74, 0x61, 0x69, 0x2d, 0x77,
	0x66, 0x2d, 0x65, 0x6e, 0x67, 0x69, 0x6e, 0x65,
}

// derivedUUID 把一个确定性名称映射为确定性 uuid。
func derivedUUID(name string) [16]byte {
	h := sha256.New()
	h.Write(uuidNamespace[:])
	h.Write([]byte(name))
	sum := h.Sum(nil)

	var out [16]byte
	copy(out[:], sum[:16])
	out[6] = (out[6] & 0x0f) | 0x80 // version 8
	out[8] = (out[8] & 0x3f) | 0x80 // variant RFC4122
	return out
}

// timerUUID 由解释器的 timer_id 字符串派生。
func timerUUID(timerID string) [16]byte { return derivedUUID("timer:" + timerID) }

// humanTaskUUID 由解释器的 human_task_id 字符串派生。
func humanTaskUUID(taskID string) [16]byte { return derivedUUID("human_task:" + taskID) }

// HumanTaskDBID returns the persisted UUID for an interpreter human_task_id.
// Platform adapters use it to bind external actions to the exact Run snapshot.
func HumanTaskDBID(taskID string) string { return uuidString(uuidOf(humanTaskUUID(taskID))) }

// outboxUUID 由 run_id、事件序号与命令在本次转换中的序号派生。
//
// 必须含 index：一次转换可能产生多条 outbox（例如人工任务创建同时发通知），
// 只用 run+seq 会让它们撞同一个主键，被 ON CONFLICT DO NOTHING 悄悄吞掉。
func outboxUUID(runID string, seq int64, index int) [16]byte {
	return derivedUUID("outbox:" + runID + ":" + strconv.FormatInt(seq, 10) + ":" + strconv.Itoa(index))
}

// taskUUID 由 run_id、node_id 与 attempt 派生，与 uq_tasks_identity 的唯一键同构。
func taskUUID(runID, nodeID string, attempt int) [16]byte {
	return derivedUUID("task:" + runID + ":" + nodeID + ":" + strconv.Itoa(attempt))
}
