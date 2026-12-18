package engine

import "testing"

func TestDecodeHumanTaskActionSignalRequiresStableTaskKey(t *testing.T) {
	payload := []byte(`{"schema_version":1,"kind":"human_task_action","human_task_id":"123e4567-e89b-12d3-a456-426614174000","human_task_key":"ht:run:review:1","task_status":"completed","action_key":"approve","decided_by":"123e4567-e89b-12d3-a456-426614174001"}`)
	var decoded humanTaskActionSignal
	if err := decodeHumanTaskActionSignal(payload, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.HumanTaskKey != "ht:run:review:1" {
		t.Fatalf("task key=%q", decoded.HumanTaskKey)
	}
	withoutKey := []byte(`{"schema_version":1,"kind":"human_task_action","human_task_id":"123e4567-e89b-12d3-a456-426614174000","task_status":"completed","action_key":"approve","decided_by":"123e4567-e89b-12d3-a456-426614174001"}`)
	if err := decodeHumanTaskActionSignal(withoutKey, &decoded); err == nil {
		t.Fatal("signal without human_task_key accepted")
	}
}
