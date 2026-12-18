package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/google/uuid"
)

const humanTaskActionSignalName = "human_task.completed"

type humanTaskActionSignal struct {
	SchemaVersion int    `json:"schema_version"`
	Kind          string `json:"kind"`
	HumanTaskID   string `json:"human_task_id"`
	HumanTaskKey  string `json:"human_task_key"`
	TaskStatus    string `json:"task_status"`
	ActionKey     string `json:"action_key"`
	DecidedBy     string `json:"decided_by"`
}

func decodeHumanTaskActionSignal(payload []byte, out *humanTaskActionSignal) error {
	if out == nil {
		return fmt.Errorf("engine: nil human task action output")
	}
	var signal humanTaskActionSignal
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&signal); err != nil {
		return fmt.Errorf("engine: decode human task action signal: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("engine: trailing data in human task action signal")
	}
	if signal.SchemaVersion != 1 || signal.Kind != "human_task_action" ||
		signal.TaskStatus != "completed" && signal.TaskStatus != "rejected" ||
		signal.HumanTaskKey == "" || signal.ActionKey == "" || signal.DecidedBy == "" {
		return fmt.Errorf("engine: invalid human task action signal")
	}
	if _, err := uuid.Parse(signal.HumanTaskID); err != nil {
		return fmt.Errorf("engine: invalid human task action human_task_id: %w", err)
	}
	if _, err := uuid.Parse(signal.DecidedBy); err != nil {
		return fmt.Errorf("engine: invalid human task action decided_by: %w", err)
	}
	*out = signal
	return nil
}
