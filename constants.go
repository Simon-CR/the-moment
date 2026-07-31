// SPDX-License-Identifier: GPL-3.0-or-later
// The Moment — derived from FilaBridge (https://github.com/needo37/filabridge)
// Copyright (C) 2025 needo37 / Copyright (C) 2026 maudy2u

package main

// Printer states — matches PrusaLink /api/v1/status printer.state values exactly
const (
	StateIdle          = "IDLE"
	StatePrinting      = "PRINTING"
	StateFinished      = "FINISHED"
	StatePaused        = "PAUSED"    // User-initiated pause
	StateStopped       = "STOPPED"   // Job was cancelled / stopped
	StateAttention     = "ATTENTION" // Filament runout / change required
	StateOffline       = "offline"   // Cannot reach printer
	StateNotConfigured = "not_configured"
	StateVirtual       = "virtual"    // Virtual test printer — no hardware
	StateOctoPrint     = "octoprint"  // OctoPrint push-only printer
)

// Default configuration values
const (
	DefaultSpoolmanURL          = "http://localhost:7912"
	DefaultWebPort              = "5000"
	DefaultPollInterval         = 30
	DefaultLocationSyncInterval = 5 // minutes
	DefaultDBFileName           = "the-moment.db"
)

// Database configuration keys
const (
	ConfigKeyPrinterIPs                      = "printer_ips"
	ConfigKeyAPIKey                          = "prusalink_api_key"
	ConfigKeySpoolmanURL                     = "spoolman_url"
	ConfigKeyPollInterval                    = "poll_interval"
	ConfigKeyLocationSyncInterval            = "location_sync_interval"
	ConfigKeyWebPort                         = "web_port"
	ConfigKeyPrusaLinkTimeout                = "prusalink_timeout"
	ConfigKeyPrusaLinkFileDownloadTimeout    = "prusalink_file_download_timeout"
	ConfigKeySpoolmanTimeout                 = "spoolman_timeout"
	ConfigKeyAutoAssignPreviousSpoolEnabled = "auto_assign_previous_spool_enabled"
	ConfigKeyTheMomentAPIKey                = "the_moment_api_key"
	ConfigKeyOctoPrintDebug                 = "octoprint_debug"

	// NFC workflow location names stored in Spoolman.
	// nfc_trash_location: where finished/empty spools go so the tag can be re-programmed.
	// nfc_inventory_location: default storage when a spool is displaced from a toolhead.
	ConfigKeyNFCTrashLocation    = "nfc_trash_location"
	ConfigKeyNFCInventoryLocation = "nfc_inventory_location"

	// NFC tap-tap engine (Stage 5): seconds a first tap stays pending before a second
	// tap is treated as a fresh first tap. Default 15. Boundary semantics decided in Stage 5.
	ConfigKeyNFCTapTimeoutSeconds = "nfc_tap_timeout_seconds"

	// Spoolman location sync: keeps Spoolman spool location fields in sync with The Moment toolhead assignments.
	// Format written to Spoolman: "{printer_name} - T{toolhead_index}" (e.g. "Roci - T0").
	ConfigKeySpoolmanLocationSyncEnabled = "spoolman_location_sync_enabled"

	// Cost calculation config keys
	ConfigKeyCostElectricityRate = "cost_electricity_rate" // $/kWh
	ConfigKeyCostPrinterWattage  = "cost_printer_wattage"  // Watts
	ConfigKeyCostMaintenanceRate = "cost_maintenance_rate" // $/hour
	ConfigKeyCostDepreciationRate= "cost_depreciation_rate"// $/hour (printer depreciation)
	ConfigKeyCostMarginPercent   = "cost_margin_percent"   // % markup over cost
	ConfigKeyCostCurrency        = "cost_currency"         // e.g. "USD", "CAD"
)

// HTTP timeouts
const (
	PrusaLinkTimeout             = 10  // seconds
	PrusaLinkFileDownloadTimeout = 600 // seconds — kept for backward compat; no longer used as a hard download deadline
	SpoolmanTimeout              = 10  // seconds
)

// Printer model detection patterns
const (
	ModelCorePattern = "core"
	ModelXLPattern   = "xl"
	ModelMK4Pattern  = "mk4"
	ModelMK3Pattern  = "mk3"
	ModelMiniPattern = "mini"
)

// Printer model names
const (
	ModelCoreOne  = "CORE One"
	ModelCoreOneL = "CORE One L"
	ModelXL       = "XL"
	ModelMK4      = "MK4"
	ModelMK35     = "MK3.5"
	ModelMiniPlus = "MINI+"
	ModelUnknown  = "Unknown"
)

// MaxToolheads is the upper bound for toolhead slots.
// Set to 16 to cover INDX 8-head plus future expansion.
const MaxToolheads = 16

// Printer type identifiers stored in printer_configs.printer_type.
const (
	PrinterTypePrusaLink = "prusalink"
	PrinterTypeOctoPrint = "octoprint"
	PrinterTypeBambu     = "bambu"
	PrinterTypeMoonraker = "moonraker" // Klipper printers, via the Moonraker API
)

// ConfigKeyBambuDebug enables verbose Bambu MQTT debug logging when set to "true".
const ConfigKeyBambuDebug = "bambu_debug"

// ConfigKeyMoonrakerLogOnly makes Moonraker printers compute filament usage and
// log it without writing to Spoolman.
//
// This defaults to on and is the recommended mode, not a temporary one.
// Moonraker's own [spoolman] component already reports usage to Spoolman by the
// same extruder-axis method, and it is what drives the spool display in Mainsail
// and Fluidd — the UIs people actually watch during a print. Leaving it to write
// avoids double-counting while The Moment still tracks usage for history, cost
// and sufficiency warnings.
//
// Set to "false" only after removing [spoolman] from moonraker.conf. Doing it
// the other way round deducts every print twice, which cannot be undone without
// editing Spoolman by hand — so anything that is not an explicit "false",
// including a typo or an unreadable database, leaves writing off.
const ConfigKeyMoonrakerLogOnly = "moonraker_log_only"

// Print gateway config keys.
//
// The gateway lets a slicer send a job to The Moment instead of straight to the
// printer, so filament sufficiency is checked BEFORE the machine commits rather
// than reported once it is already heating.
//
// It is strictly opt-in. Witness mode — the historical passive behaviour — stays
// the default and a fully supported configuration, not a degraded fallback: as a
// gateway, The Moment being down means you cannot print through it, which is not
// a trade every install should be made to accept. When disabled the listener is
// never created, so the mode is enforced by the socket not existing rather than
// by a flag checked per request.
const (
	// ConfigKeyGatewayEnabled turns the gateway listener on. Anything other than
	// an explicit "true" leaves it off, so a typo or unreadable database keeps
	// the passive behaviour rather than silently putting The Moment in the path
	// of every print.
	ConfigKeyGatewayEnabled = "gateway_enabled"

	// ConfigKeyGatewayPort is the gateway's own listen port, deliberately not
	// the main web port: The Moment already serves GET /api/version with its own
	// payload for the OctoPrint plugin, and a slicer needs that path to return
	// an OctoPrint-shaped response instead. Separate listeners keep both honest.
	ConfigKeyGatewayPort = "gateway_port"

	// ConfigKeyGatewaySpoolProblemMode decides what happens when a job is
	// refused for a reason the user can fix on the spot — no spool assigned, the
	// wrong material, or not enough left.
	//
	//	"reject" (default) — bounce it back and forget it
	//	"hold"             — bounce it back but keep it briefly in memory so the
	//	                     spool can be corrected in The Moment and the job
	//	                     released without re-slicing
	//
	// Any other failure (unparseable file, unknown printer, printer offline) is
	// always rejected outright regardless of this setting.
	ConfigKeyGatewaySpoolProblemMode = "gateway_spool_problem_mode"

	// ConfigKeyGatewayHoldTTLMinutes bounds how long a held job survives.
	//
	// A held job lives in memory only and is dropped on restart. The Moment is
	// not a G-code repository: a file it accepts is processed and released, and
	// a hold is a short-lived decision point, not storage.
	ConfigKeyGatewayHoldTTLMinutes = "gateway_hold_ttl_minutes"
)

// Values for ConfigKeyGatewaySpoolProblemMode.
const (
	GatewaySpoolProblemReject = "reject"
	GatewaySpoolProblemHold   = "hold"
)

// DefaultGatewayPort is separate from DefaultWebPort so enabling the gateway
// never disturbs the main interface.
const DefaultGatewayPort = "5001"

// DefaultGatewayHoldTTLMinutes is long enough to walk to another screen and fix
// a spool, short enough that a forgotten job does not linger.
const DefaultGatewayHoldTTLMinutes = 10

// Backup config keys
const (
	ConfigKeyLastBackupTime = "last_backup_time"
	ConfigKeyRestorePending = "restore_pending"
)

// Backup scope constants
const (
	BackupScopeAll     = "all"
	BackupScopeDB      = "db"
	BackupScopeGcode   = "gcode"
	BackupScopeUploads = "uploads"
)
