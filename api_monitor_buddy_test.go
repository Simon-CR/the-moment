package main

import "testing"

// The exact /api/v1/status body a Core One on Buddy 6.5.7 sends while printing.
// filament_change_in was undeclared, so this fired an alert on every print —
// and the alert was rendered with a data-loss failure's copy, telling the user
// to correct Spoolman by hand when nothing had gone wrong.
func TestAPIShapeMonitor_BuddyFilamentChangeIn_NoAlert(t *testing.T) {
	m := NewAPIShapeMonitor()
	body := []byte(`{
		"job":{"id":413,"progress":0.00,"time_remaining":12540,
		       "filament_change_in":12540,"time_printing":47},
		"storage":{"path":"/usb/","name":"usb","read_only":false},
		"printer":{"state":"PRINTING","temp_bed":35.5,"target_bed":40.0,
		           "temp_nozzle":152.8,"target_nozzle":170.0,"axis_z":260.0,
		           "flow":100,"speed":100,"fan_hotend":3168,"fan_print":0}
	}`)

	added, _, changed := m.Check("status", body)
	if changed {
		t.Fatalf("alerted on a normal Buddy 6.5.7 print: %v", added)
	}
}

// The guard must still earn its keep — a genuinely new field has to alert.
func TestAPIShapeMonitor_StillCatchesAGenuinelyNewField(t *testing.T) {
	m := NewAPIShapeMonitor()
	body := []byte(`{"job":{"id":1,"filament_change_in":10,"nozzle_wear_estimate":0.4}}`)

	added, _, changed := m.Check("status", body)
	if !changed {
		t.Fatal("did not notice an unknown field")
	}
	found := false
	for _, p := range added {
		if p == "/job/nozzle_wear_estimate" {
			found = true
		}
		if p == "/job/filament_change_in" {
			t.Fatal("filament_change_in reported as unknown after being declared")
		}
	}
	if !found {
		t.Fatalf("the unknown field was not named: %v", added)
	}
}
