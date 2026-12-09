package app

import (
	"encoding/json"
	"testing"

	"algorithm-platform/internal/domain/port"
)

func TestWithSessionInjectsTopLevel(t *testing.T) {
	body := []byte(`{"data":{"n":12345678901234567890},"code":0}`)
	got := withSession(body, "s\"1\n")

	var env map[string]json.RawMessage
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("result is not a JSON object: %v", err)
	}
	var sessionID string
	if err := json.Unmarshal(env["sessionId"], &sessionID); err != nil || sessionID != "s\"1\n" {
		t.Fatalf("sessionId = %q, %v; want the escaped original value", env["sessionId"], err)
	}
	// Large numeric literals must survive byte-for-byte (no float64 round trip).
	if string(env["data"]) != `{"n":12345678901234567890}` {
		t.Fatalf("data = %s, numeric literal was not preserved verbatim", env["data"])
	}
	if string(env["code"]) != "0" {
		t.Fatalf("code = %s, want 0", env["code"])
	}
}

func TestWithSessionOverwritesExistingSessionID(t *testing.T) {
	got := withSession([]byte(`{"sessionId":"old"}`), "new")
	var env map[string]json.RawMessage
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("result is not a JSON object: %v", err)
	}
	if string(env["sessionId"]) != `"new"` {
		t.Fatalf("sessionId = %s, want new", env["sessionId"])
	}
}

func TestWithSessionNonObjectPassthrough(t *testing.T) {
	for _, body := range [][]byte{[]byte(`[1,2]`), []byte(`null`), []byte(`42`), []byte(`not json`)} {
		if got := withSession(body, "s1"); string(got) != string(body) {
			t.Fatalf("withSession(%s) = %s, want unchanged", body, got)
		}
	}
}

func TestEnrichAlgorithmMeta(t *testing.T) {
	body := []byte(`{"data":{"result":"ok"},"code":0}`)
	got := enrichAlgorithmMeta(body, "demo", "Demo Name", port.InstanceInfo{Version: "v1", VersionID: "ver-1"})

	var env map[string]json.RawMessage
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("result is not a JSON object: %v", err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(env["data"], &data); err != nil {
		t.Fatalf("data is not a JSON object: %v", err)
	}
	var meta struct {
		Code      string `json:"code"`
		Name      string `json:"name"`
		Version   string `json:"version"`
		VersionID string `json:"versionId"`
	}
	if err := json.Unmarshal(data["algorithm"], &meta); err != nil {
		t.Fatalf("algorithm block missing or invalid: %v", err)
	}
	if meta.Code != "demo" || meta.Name != "Demo Name" || meta.Version != "v1" || meta.VersionID != "ver-1" {
		t.Fatalf("meta = %+v", meta)
	}
	if string(data["result"]) != `"ok"` {
		t.Fatalf("existing data fields must be preserved, result = %s", data["result"])
	}
}

func TestEnrichAlgorithmMetaDefaultsNameToCode(t *testing.T) {
	got := enrichAlgorithmMeta([]byte(`{"data":{}}`), "demo", "", port.InstanceInfo{})
	var env map[string]json.RawMessage
	if err := json.Unmarshal(got, &env); err != nil {
		t.Fatalf("result is not a JSON object: %v", err)
	}
	var data map[string]json.RawMessage
	_ = json.Unmarshal(env["data"], &data)
	var meta map[string]string
	if err := json.Unmarshal(data["algorithm"], &meta); err != nil || meta["name"] != "demo" {
		t.Fatalf("name = %q, %v; want demo", meta["name"], err)
	}
}

func TestEnrichAlgorithmMetaUnchangedWhenDataNotObject(t *testing.T) {
	for _, body := range [][]byte{
		[]byte(`{"data":[1,2]}`),
		[]byte(`{"data":"str"}`),
		[]byte(`{"other":1}`),
		[]byte(`null`),
		[]byte(`[1]`),
	} {
		if got := enrichAlgorithmMeta(body, "c", "n", port.InstanceInfo{}); string(got) != string(body) {
			t.Fatalf("enrichAlgorithmMeta(%s) = %s, want unchanged", body, got)
		}
	}
}

func BenchmarkWithSession(b *testing.B) {
	body := []byte(`{"data":{"values":[1,2,3],"n":12345678901234567890},"code":0}`)
	for i := 0; i < b.N; i++ {
		_ = withSession(body, "sess-1")
	}
}

func BenchmarkEnrichAlgorithmMeta(b *testing.B) {
	body := []byte(`{"data":{"values":[1,2,3],"n":12345678901234567890},"code":0}`)
	for i := 0; i < b.N; i++ {
		_ = enrichAlgorithmMeta(body, "demo", "Demo", port.InstanceInfo{Version: "v1", VersionID: "ver-1"})
	}
}
