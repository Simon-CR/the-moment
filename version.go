// SPDX-License-Identifier: GPL-3.0-or-later
// The Moment — derived from FilaBridge (https://github.com/needo37/filabridge)
// Copyright (C) 2025 needo37 / Copyright (C) 2026 maudy2u

package main

// AppVersion is the single source of truth for The Moment's version.
// Bump this value when releasing; all other references (API, UI, ping) pick it up automatically.
//
// The -beta suffix marks this as a FORK build (Simon-CR/the-moment), not an
// upstream release. It carries the print-gateway work, which upstream does not
// have — so a running instance reporting this version is deliberately
// distinguishable from a stock 1.1.1.
const AppVersion = "1.2.0-beta.1"
