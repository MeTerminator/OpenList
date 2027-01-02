package _123

import (
	"strings"
	"testing"
)

func TestEffectiveDeviceName(t *testing.T) {
	d := &Pan123{Addition: Addition{DeviceName: "  MyCustomDevice  "}}
	got, uuid := d.effectiveDeviceName(true)
	if got != "MyCustomDevice" {
		t.Fatalf("expected MyCustomDevice, got %q", got)
	}
	if len(uuid) != 32 {
		t.Fatalf("expected 32-char loginUUID, got %q", uuid)
	}
	h := d.headers()
	if h["devicename"] != "MyCustomDevice" || h["devicetype"] != "MyCustomDevice" || h["devicemodel"] != "MyCustomDevice" || h["loginuuid"] != uuid {
		t.Fatalf("unexpected headers: %#v", h)
	}

	dRand := &Pan123{}
	first, _ := dRand.effectiveDeviceName(true)
	if !strings.HasPrefix(first, "OpenList-") || len(first) <= len("OpenList-") {
		t.Fatalf("unexpected random device name %q", first)
	}
	if same, _ := dRand.effectiveDeviceName(false); same != first {
		t.Fatalf("expected cached random device name %q, got %q", first, same)
	}
	second, _ := dRand.effectiveDeviceName(true)
	if !strings.HasPrefix(second, "OpenList-") || second == first {
		t.Fatalf("expected new random device name on regenerate, got %q (prev %q)", second, first)
	}
}
