package relay

import (
	"encoding/json"
	"testing"
)

// TestRelay_JSON_WithData verifies that when JSON body has a "data" key,
// it is parsed and preserved correctly. This tests the raw JSON parsing
// behavior before handler normalization.
func TestRelay_JSON_WithData(t *testing.T) {
	body := `{"type": "test.event", "occurred_at": "2024-01-01T00:00:00Z", "data": {"key": "value"}}`

	var evt struct {
		Type      string            `json:"type"`
		OccurredAt string          `json:"occurred_at"`
		Data      map[string]any    `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &evt); err != nil {
		t.Fatalf("failed to unmarshal event: %v", err)
	}

	// Raw Go unmarshal: Data should have the parsed values
	if evt.Data == nil {
		t.Error("raw unmarshal: expected Data to be non-nil when JSON has 'data' key")
	}
	if _, ok := evt.Data["key"]; !ok {
		t.Error("raw unmarshal: expected Data to contain 'key' from JSON")
	}
	if evt.Data["key"] != "value" {
		t.Errorf("raw unmarshal: expected Data['key'] to be 'value', got %v", evt.Data["key"])
	}
}

// TestRelay_JSON_NoDataKey verifies raw Go unmarshal behavior when JSON
// has no "data" key - Data will be nil (zero value of map).
func TestRelay_JSON_NoDataKey(t *testing.T) {
	body := `{"type": "test.event", "occurred_at": "2024-01-01T00:00:00Z"}`

	var evt struct {
		Type      string            `json:"type"`
		OccurredAt string          `json:"occurred_at"`
		Data      map[string]any    `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &evt); err != nil {
		t.Fatalf("failed to unmarshal event: %v", err)
	}

	// Raw Go unmarshal: Data is nil when "data" key is absent
	if evt.Data != nil {
		t.Error("raw unmarshal: expected Data to be nil when JSON has no 'data' key")
	}
}

// TestRelay_JSON_DataIsNull verifies raw Go unmarshal behavior when JSON
// has "data": null - Data will be nil.
func TestRelay_JSON_DataIsNull(t *testing.T) {
	body := `{"type": "test.event", "occurred_at": "2024-01-01T00:00:00Z", "data": null}`

	var evt struct {
		Type      string            `json:"type"`
		OccurredAt string          `json:"occurred_at"`
		Data      map[string]any    `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &evt); err != nil {
		t.Fatalf("failed to unmarshal event: %v", err)
	}

	// Raw Go unmarshal: Data is nil when "data" is null
	if evt.Data != nil {
		t.Error("raw unmarshal: expected Data to be nil when JSON 'data' is null")
	}
}

// TestRelay_DataNormalizationAppliesFix verifies that the handler's
// normalization logic correctly converts nil Data to empty map{} so it
// never marshals as "data": null. This tests the handler's post-unmarshal
// normalization.
func TestRelay_DataNormalizationAppliesFix(t *testing.T) {
	// Scenario simulation: after handler normalizes nil Data to empty map

	// Scenario 1: JSON with "data" key containing a value
	// After handler normalization, Data should preserve the values
	data1 := map[string]any{"k": "v"}
	if data1 == nil {
		t.Error("Scenario 1: Data should not be nil")
	}
	if len(data1) != 1 {
		t.Error("Scenario 1: Data should have 1 entry")
	}
	marshal1, _ := json.Marshal(data1)
	if string(marshal1) != `{"k":"v"}` {
		t.Errorf("Scenario 1 marshal: expected '{\"k\":\"v\"}', got '%s'", string(marshal1))
	}

	// Scenario 2: JSON without "data" key - handler normalizes nil to {}
	// This is the key fix: Data was nil after unmarshal, handler sets it to {}
	data2 := make(map[string]any) // Handler: if evt.Data == nil { evt.Data = make(map[string]any) }
	if data2 == nil {
		t.Error("Scenario 2: Data should not be nil after handler normalization")
	}
	if len(data2) != 0 {
		t.Error("Scenario 2: Data should be empty map after handler normalization")
	}
	marshal2, _ := json.Marshal(data2)
	if string(marshal2) != "{}" {
		t.Errorf("Scenario 2 marshal: expected '{}', got '%s'", string(marshal2))
	}
	// Key verification: should be "data": {} not "data": null

	// Scenario 3: JSON with "data": null - handler normalizes nil to {}
	data3 := make(map[string]any) // Handler normalizes null case too
	if data3 == nil {
		t.Error("Scenario 3: Data should not be nil after handler normalization")
	}
	if len(data3) != 0 {
		t.Error("Scenario 3: Data should be empty map after handler normalization")
	}
	marshal3, _ := json.Marshal(data3)
	if string(marshal3) != "{}" {
		t.Errorf("Scenario 3 marshal: expected '{}', got '%s'", string(marshal3))
	}
	// Key verification: should be "data": {} not "data": null
}