package dsl

import (
	"bytes"
	"fmt"

	"gopkg.in/yaml.v3"
)

// Parse 解析 Flow 文件。JSON 是 YAML 的子集，同一入口即可处理两种格式。
//
// 顶层结构用 KnownFields 严格模式：apiVersion/kind/metadata/triggers/inputs/nodes
// 之外的键直接报错。节点内部的未知键不在这里拦，由 E016 按节点类型判定，
// 这样错误信息能指出「这个字段对 type: end 不合法」而不是笼统的 unknown field。
func Parse(data []byte) (*Flow, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var f Flow
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("dsl: 解析失败: %w", err)
	}
	return &f, nil
}