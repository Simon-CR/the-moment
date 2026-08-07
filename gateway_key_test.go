package main

import (
	"strings"
	"testing"
)

// Keys are stored per printer rather than derived from its identity. These
// cover the three properties that change buys, plus the one that had to be
// preserved.

func gatewayKeyTestBridge(t *testing.T) *FilamentBridge {
	t.Helper()
	b := newTestBridge(t)
	for _, id := range []string{"prusa-1", "prusa-2"} {
		if err := b.SavePrinterConfig(id, PrinterConfig{
			Name:        id,
			IPAddress:   "192.168.1.10",
			Toolheads:   1,
			PrinterType: PrinterTypePrusaLink,
		}); err != nil {
			t.Fatalf("seeding %s: %v", id, err)
		}
	}
	return b
}

// Each printer gets its own key, and asking twice returns the same one.
func TestGatewayKey_DistinctAndStable(t *testing.T) {
	b := gatewayKeyTestBridge(t)

	k1, err := b.GatewayKeyFor("prusa-1")
	if err != nil {
		t.Fatalf("GatewayKeyFor(prusa-1): %v", err)
	}
	k2, err := b.GatewayKeyFor("prusa-2")
	if err != nil {
		t.Fatalf("GatewayKeyFor(prusa-2): %v", err)
	}

	if k1 == k2 {
		t.Fatalf("two printers share a key: %q", k1)
	}
	if !strings.HasPrefix(k1, "tm_") || len(k1) != 23 {
		t.Fatalf("unexpected key shape: %q", k1)
	}

	again, err := b.GatewayKeyFor("prusa-1")
	if err != nil {
		t.Fatalf("second GatewayKeyFor: %v", err)
	}
	if again != k1 {
		t.Fatalf("key not stable across calls: %q then %q", k1, again)
	}
}

// A key resolves to its own printer and nothing else.
func TestGatewayKey_ResolvesToOwner(t *testing.T) {
	b := gatewayKeyTestBridge(t)
	k1, _ := b.GatewayKeyFor("prusa-1")
	k2, _ := b.GatewayKeyFor("prusa-2")

	if id, _, ok := b.PrinterByGatewayKey(k1); !ok || id != "prusa-1" {
		t.Fatalf("k1 resolved to %q (ok=%v), want prusa-1", id, ok)
	}
	if id, _, ok := b.PrinterByGatewayKey(k2); !ok || id != "prusa-2" {
		t.Fatalf("k2 resolved to %q (ok=%v), want prusa-2", id, ok)
	}
	if _, _, ok := b.PrinterByGatewayKey("tm_deadbeefdeadbeefdead"); ok {
		t.Fatal("an unknown key resolved to a printer")
	}
	// An empty key must never match a printer that has not been issued one.
	if _, _, ok := b.PrinterByGatewayKey(""); ok {
		t.Fatal("the empty key resolved to a printer")
	}
}

// The whole point of storing keys: renaming a printer used to change its key,
// silently breaking every slicer profile pointed at it.
func TestGatewayKey_SurvivesRename(t *testing.T) {
	b := gatewayKeyTestBridge(t)
	before, err := b.GatewayKeyFor("prusa-1")
	if err != nil {
		t.Fatalf("GatewayKeyFor: %v", err)
	}

	configs, _ := b.GetAllPrinterConfigs()
	c := configs["prusa-1"]
	c.Name = "Prusa Core One (kitchen)"
	c.GatewayKey = "" // as the JSON API delivers it - the field is json:"-"
	if err := b.SavePrinterConfig("prusa-1", c); err != nil {
		t.Fatalf("rename: %v", err)
	}

	after, err := b.GatewayKeyFor("prusa-1")
	if err != nil {
		t.Fatalf("GatewayKeyFor after rename: %v", err)
	}
	if after != before {
		t.Fatalf("rename changed the key: %q -> %q", before, after)
	}
	if id, _, ok := b.PrinterByGatewayKey(before); !ok || id != "prusa-1" {
		t.Fatalf("old key stopped resolving after rename (ok=%v, id=%q)", ok, id)
	}
}

// Saving a config with an empty key must not wipe the stored one, because that
// is exactly what every edit-dialog save sends.
func TestGatewayKey_NotWipedByOrdinarySave(t *testing.T) {
	b := gatewayKeyTestBridge(t)
	key, _ := b.GatewayKeyFor("prusa-1")

	configs, _ := b.GetAllPrinterConfigs()
	c := configs["prusa-1"]
	c.GatewayKey = ""
	c.IPAddress = "192.168.1.99"
	if err := b.SavePrinterConfig("prusa-1", c); err != nil {
		t.Fatalf("save: %v", err)
	}

	configs, _ = b.GetAllPrinterConfigs()
	if got := configs["prusa-1"].GatewayKey; got != key {
		t.Fatalf("ordinary save wiped the key: %q -> %q", key, got)
	}
}

// Regeneration is per printer, and leaves the others alone.
func TestGatewayKey_RegenerateIsPerPrinter(t *testing.T) {
	b := gatewayKeyTestBridge(t)
	old1, _ := b.GatewayKeyFor("prusa-1")
	old2, _ := b.GatewayKeyFor("prusa-2")

	new1, err := b.RegenerateGatewayKey("prusa-1")
	if err != nil {
		t.Fatalf("RegenerateGatewayKey: %v", err)
	}
	if new1 == old1 {
		t.Fatal("regenerate returned the same key")
	}
	if _, _, ok := b.PrinterByGatewayKey(old1); ok {
		t.Fatal("the old key still resolves after regeneration")
	}
	if id, _, ok := b.PrinterByGatewayKey(new1); !ok || id != "prusa-1" {
		t.Fatalf("new key does not resolve (ok=%v, id=%q)", ok, id)
	}

	current2, _ := b.GatewayKeyFor("prusa-2")
	if current2 != old2 {
		t.Fatalf("regenerating one printer changed another: %q -> %q", old2, current2)
	}
}
