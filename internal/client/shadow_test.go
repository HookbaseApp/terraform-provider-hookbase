package client

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRouteDecodesShadowFields(t *testing.T) {
	var live Route
	if err := json.Unmarshal([]byte(`{"id":"r","mode":"live","sampleRate":null}`), &live); err != nil {
		t.Fatal(err)
	}
	if live.Mode == nil || *live.Mode != "live" || live.SampleRate != nil {
		t.Errorf("live route: mode=%v sampleRate=%v", live.Mode, live.SampleRate)
	}

	var shadow Route
	_ = json.Unmarshal([]byte(`{"id":"r","mode":"shadow","sampleRate":0.25}`), &shadow)
	if shadow.Mode == nil || *shadow.Mode != "shadow" || shadow.SampleRate == nil || *shadow.SampleRate != 0.25 {
		t.Errorf("shadow route: mode=%v sampleRate=%v", shadow.Mode, shadow.SampleRate)
	}

	// An open set: a mode added to the API later decodes as sent instead of failing.
	var future Route
	if err := json.Unmarshal([]byte(`{"id":"r","mode":"canary","sampleRate":1}`), &future); err != nil {
		t.Fatalf("unknown mode: %v", err)
	}
	if future.Mode == nil || *future.Mode != "canary" {
		t.Errorf("mode = %v, want canary", future.Mode)
	}

	var old Route
	_ = json.Unmarshal([]byte(`{"id":"r"}`), &old)
	if old.Mode != nil || old.SampleRate != nil {
		t.Errorf("route from an older API: mode=%v sampleRate=%v, want nil", old.Mode, old.SampleRate)
	}
}

func TestRouteRequestsSampleRate(t *testing.T) {
	rate := 0.25
	b, _ := json.Marshal(CreateRouteRequest{Name: "n", SourceID: "s", DestinationID: "d", SampleRate: &rate})
	if !strings.Contains(string(b), `"sampleRate":0.25`) {
		t.Errorf("create body = %s, want sampleRate 0.25", b)
	}
	// Unset is left out, never sent as null.
	b, _ = json.Marshal(CreateRouteRequest{Name: "n", SourceID: "s", DestinationID: "d"})
	if strings.Contains(string(b), "sampleRate") {
		t.Errorf("create body = %s, want no sampleRate", b)
	}

	b, _ = json.Marshal(UpdateRouteRequest{SampleRate: &rate})
	if string(b) != `{"sampleRate":0.25}` {
		t.Errorf("update body = %s", b)
	}
	b, _ = json.Marshal(UpdateRouteRequest{})
	if string(b) != `{}` {
		t.Errorf("empty update body = %s, want {}", b)
	}
}

func TestDestinationPurpose(t *testing.T) {
	var d Destination
	if err := json.Unmarshal([]byte(`{"id":"d","purpose":"shadow"}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.Purpose == nil || *d.Purpose != "shadow" {
		t.Errorf("purpose = %v, want shadow", d.Purpose)
	}
	d = Destination{}
	if err := json.Unmarshal([]byte(`{"id":"d","purpose":"mirror"}`), &d); err != nil || d.Purpose == nil || *d.Purpose != "mirror" {
		t.Errorf("unknown purpose: %v, %v", d.Purpose, err)
	}

	shadow := "shadow"
	b, _ := json.Marshal(CreateDestinationRequest{Name: "n", Slug: "s", URL: "https://x.test", Purpose: &shadow})
	if !strings.Contains(string(b), `"purpose":"shadow"`) {
		t.Errorf("create body = %s, want purpose", b)
	}
	b, _ = json.Marshal(CreateDestinationRequest{Name: "n", Slug: "s", URL: "https://x.test"})
	if strings.Contains(string(b), "purpose") {
		t.Errorf("create body = %s, want no purpose", b)
	}
	// The update body has no purpose field at all: it never changes.
	b, _ = json.Marshal(UpdateDestinationRequest{})
	if strings.Contains(string(b), "purpose") {
		t.Errorf("update body = %s, want no purpose", b)
	}
}
