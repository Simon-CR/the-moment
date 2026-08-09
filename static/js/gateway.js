// Print gateway settings, per-printer slicer keys, and the jobs it held back.
//
// The gateway is off by default and most installs will leave it that way, so
// nothing here assumes it is running: every panel degrades to a plain "it's off"
// message rather than an error.

// Config keys, matching constants.go.
const GATEWAY_KEYS = {
    enabled: 'gateway_enabled',
    port: 'gateway_port',
    mode: 'gateway_spool_problem_mode',
    ttl: 'gateway_hold_ttl_minutes',
};

function loadGatewaySettings() {
    fetch('/api/config')
        .then(r => r.json())
        .then(config => {
            // Defaults here match the Go side so a fresh install shows what it
            // will actually do, not a blank form.
            gwSetValue('gatewayEnabled', config[GATEWAY_KEYS.enabled] === 'true' ? 'true' : 'false');
            gwSetValue('gatewayPort', config[GATEWAY_KEYS.port] || '5001');
            gwSetValue('gatewaySpoolProblemMode', config[GATEWAY_KEYS.mode] || 'reject');
            gwSetValue('gatewayHoldTTL', config[GATEWAY_KEYS.ttl] || '10');
        })
        .catch(err => console.error('Failed to load gateway settings:', err));

    loadGatewayKeys();
    loadHeldJobs();
    loadGatewayActivity();

    // A 2 MB file over a printer's own wireless takes the better part of a
    // minute, so an in-flight job needs refreshing to be worth showing at all.
    if (!window.__gatewayActivityTimer) {
        window.__gatewayActivityTimer = setInterval(() => {
            if (document.getElementById('gatewayActivity')) {
                loadGatewayActivity();
            }
        }, 5000);
    }
}

function gwSetValue(id, value) {
    const el = document.getElementById(id);
    if (el) el.value = value;
}

function saveGatewaySettings() {
    const port = parseInt(document.getElementById('gatewayPort').value, 10);
    if (!port || port < 1 || port > 65535) {
        showToast('Port must be between 1 and 65535', 'error');
        return;
    }

    const ttl = parseInt(document.getElementById('gatewayHoldTTL').value, 10);
    if (!ttl || ttl < 1) {
        showToast('Hold time must be at least 1 minute', 'error');
        return;
    }

    const enabled = document.getElementById('gatewayEnabled').value;
    const payload = {};
    payload[GATEWAY_KEYS.enabled] = enabled;
    payload[GATEWAY_KEYS.port] = String(port);
    payload[GATEWAY_KEYS.mode] = document.getElementById('gatewaySpoolProblemMode').value;
    payload[GATEWAY_KEYS.ttl] = String(ttl);

    fetch('/api/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
    })
        .then(r => r.json().then(body => ({ ok: r.ok, body })))
        .then(({ ok, body }) => {
            if (!ok) {
                showToast(body.error || 'Could not save gateway settings', 'error');
                return;
            }
            // Say plainly that a restart is needed. Opening or closing a listening
            // socket is not something to do underneath a running process, and a
            // setting that appears saved but has not taken effect is worse than
            // one that tells you why.
            showToast('Saved — restart The Moment for the gateway change to take effect', 'success');
            loadGatewayKeys();
        })
        .catch(err => showToast('Could not save gateway settings: ' + err, 'error'));
}

// loadGatewayKeys lists each printer with the key to paste into a slicer.
function loadGatewayKeys() {
    const wrap = document.getElementById('gatewayKeys');
    if (!wrap) return;

    fetch('/api/printers')
        .then(r => r.json())
        .then(data => {
            const printers = (data && data.printers) || {};
            const ids = Object.keys(printers).filter(id => !printers[id].is_virtual);

            if (ids.length === 0) {
                wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
                    'No printers configured yet.</div>';
                return;
            }
            // Each key needs its own request; they are derived per printer.
            Promise.all(ids.map(id =>
                fetch('/api/printers/' + encodeURIComponent(id) + '/gateway-key')
                    .then(r => r.ok ? r.json() : null)
                    .catch(() => null)
            )).then(results => renderGatewayKeys(wrap, results.filter(Boolean)));
        })
        .catch(() => {
            wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
                'Could not load printer keys.</div>';
        });
}

function renderGatewayKeys(wrap, keys) {
    if (keys.length === 0) {
        wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
            'No printer keys available.</div>';
        return;
    }

    const port = (document.getElementById('gatewayPort') || {}).value || '5001';
    const host = window.location.hostname + ':' + port;

    let html = '<table style="width:100%; border-collapse:collapse; font-size:0.9em;">' +
        '<thead><tr>' +
        '<th style="text-align:left; padding:6px 8px;">Printer</th>' +
        '<th style="text-align:left; padding:6px 8px;">Hostname to enter</th>' +
        '<th style="text-align:left; padding:6px 8px;">API key</th>' +
        '<th></th></tr></thead><tbody>';

    keys.forEach(k => {
        html += '<tr style="border-top:1px solid var(--surface-border);">' +
            '<td style="padding:6px 8px;">' + gwEscapeHtml(k.printer_name) + '</td>' +
            '<td style="padding:6px 8px;"><code>' + gwEscapeHtml(host) + '</code></td>' +
            '<td style="padding:6px 8px;"><code>' + gwEscapeHtml(k.api_key) + '</code></td>' +
            '<td style="padding:6px 8px; text-align:right; white-space:nowrap;">' +
            '<button class="btn btn-secondary" style="padding:2px 10px; font-size:0.85em;" ' +
            'onclick="copyGatewayKey(\'' + gwEscapeHtml(k.api_key) + '\')">Copy</button> ' +
            '<button class="btn btn-secondary" style="padding:2px 10px; font-size:0.85em;" ' +
            'onclick="regenerateGatewayKey(\'' + gwEscapeHtml(k.printer_id) + '\', \'' +
            gwEscapeHtml(k.printer_name) + '\')" ' +
            'title="Issue a new key for this printer. The current one stops working.">New key</button>' +
            '</td></tr>';
    });

    wrap.innerHTML = html + '</tbody></table>';
}

function copyGatewayKey(key) {
    navigator.clipboard.writeText(key)
        .then(() => showToast('Key copied', 'success'))
        .catch(() => showToast('Could not copy — select and copy it manually', 'error'));
}

// ── Activity ────────────────────────────────────────────────────────────────
//
// Successes as well as refusals. A job that passed was previously forwarded and
// released with nothing said, so the check the gateway exists to perform was
// the one thing that never reported itself.

function loadGatewayActivity() {
    const wrap = document.getElementById('gatewayActivity');
    if (!wrap) return;

    Promise.all([
        fetch('/api/gateway/activity?limit=25').then(r => r.ok ? r.json() : []),
        fetch('/api/gateway/stats').then(r => r.ok ? r.json() : null)
    ]).then(([events, stats]) => {
        renderGatewayStats(stats);
        renderGatewayActivity(wrap, Array.isArray(events) ? events : []);
    }).catch(() => {
        wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
            'Could not load recent activity.</div>';
    });
}

function renderGatewayStats(stats) {
    const el = document.getElementById('gatewayStats');
    if (!el) return;
    if (!stats || (!stats.sent && !stats.refused && !stats.held && !stats.in_flight)) {
        el.innerHTML = '<span style="color:var(--text-secondary);">Nothing has been sent through the gateway yet.</span>';
        return;
    }
    const grams = n => (n >= 1000 ? (n / 1000).toFixed(2) + ' kg' : Math.round(n) + ' g');
    let html = '<strong>' + stats.sent + '</strong> sent';
    if (stats.sent) html += ' <span style="color:var(--text-secondary);">(' + grams(stats.grams_sent) + ')</span>';
    if (stats.refused) html += ' · <strong>' + stats.refused + '</strong> refused';
    if (stats.held) html += ' · <strong>' + stats.held + '</strong> held';
    if (stats.refused || stats.held) {
        html += ' <span style="color:var(--text-secondary);">(' + grams(stats.grams_stopped) + ' not started)</span>';
    }
    if (stats.in_flight) html += ' · <strong>' + stats.in_flight + '</strong> in progress';
    el.innerHTML = html;
}

function gwStatusBadge(status) {
    const map = {
        sent:        ['✓ sent',      '#2e7d32'],
        held:        ['⏸ held',      '#ef6c00'],
        refused:     ['✕ refused',   '#c62828'],
        in_flight:   ['… receiving', '#1565c0'],
        interrupted: ['⚠ interrupted', '#6d4c41']
    };
    const [label, colour] = map[status] || [status, 'var(--text-secondary)'];
    return '<span style="color:' + colour + '; font-weight:600; white-space:nowrap;">' +
        gwEscapeHtml(label) + '</span>';
}

function renderGatewayActivity(wrap, events) {
    if (events.length === 0) {
        wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
            'No jobs have come through the gateway yet.</div>';
        return;
    }

    let html = '<table style="width:100%; border-collapse:collapse; font-size:0.87em;">' +
        '<thead><tr>' +
        '<th style="text-align:left; padding:6px 8px;">When</th>' +
        '<th style="text-align:left; padding:6px 8px;">File</th>' +
        '<th style="text-align:left; padding:6px 8px;">Printer</th>' +
        '<th style="text-align:left; padding:6px 8px;">Checked</th>' +
        '<th style="text-align:left; padding:6px 8px;">Result</th>' +
        '</tr></thead><tbody>';

    events.forEach(e => {
        const when = new Date(e.started_at).toLocaleTimeString();
        // The check is the point of the whole feature, so it gets a column of
        // its own rather than being buried in a tooltip.
        const checked = e.checked || '<span style="color:var(--text-secondary);">—</span>';
        const detail = e.detail
            ? '<div style="color:var(--text-secondary); font-size:0.92em;">' +
              gwEscapeHtml(e.detail) + '</div>'
            : '';
        html += '<tr style="border-top:1px solid var(--surface-border); vertical-align:top;">' +
            '<td style="padding:6px 8px; white-space:nowrap;">' + gwEscapeHtml(when) + '</td>' +
            '<td style="padding:6px 8px; word-break:break-all;">' + gwEscapeHtml(e.filename || '—') + '</td>' +
            '<td style="padding:6px 8px;">' + gwEscapeHtml(e.printer_name || '') + '</td>' +
            '<td style="padding:6px 8px;">' + (e.checked ? gwEscapeHtml(e.checked) : checked) + '</td>' +
            '<td style="padding:6px 8px;">' + gwStatusBadge(e.status) + detail + '</td>' +
            '</tr>';
    });

    wrap.innerHTML = html + '</tbody></table>';
}

// regenerateGatewayKey issues a new key for one printer.
//
// Confirmed first, and the confirmation names the printer: this breaks the
// slicer profile pointed at it until the new key is pasted in, and with
// several printers configured it is worth being sure which one is being
// changed. Only this printer's key moves — the others are independent.
function regenerateGatewayKey(printerID, printerName) {
    const message = 'Issue a new gateway key for ' + printerName + '?\n\n' +
        'The current key stops working immediately. Any slicer profile still ' +
        'using it will be refused until you paste in the new one.\n\n' +
        'Other printers are unaffected.';
    if (!confirm(message)) return;

    fetch('/api/printers/' + encodeURIComponent(printerID) + '/gateway-key/regenerate',
        { method: 'POST' })
        .then(r => r.ok ? r.json() : r.json().then(e => Promise.reject(e)))
        .then(() => {
            showToast('New key issued for ' + printerName + ' — update the slicer', 'success');
            loadGatewayKeys();
        })
        .catch(err => {
            showToast((err && err.error) || 'Could not issue a new key', 'error');
        });
}

// loadHeldJobs renders jobs waiting on a spool decision.
function loadHeldJobs() {
    const wrap = document.getElementById('heldJobs');
    if (!wrap) return;

    fetch('/api/gateway/held')
        .then(r => r.json())
        .then(jobs => {
            if (!Array.isArray(jobs) || jobs.length === 0) {
                wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
                    'Nothing waiting.</div>';
                return;
            }

            let html = '';
            jobs.forEach(job => {
                const problems = (job.problems || [])
                    .map(p => '<li>' + gwEscapeHtml(p) + '</li>').join('');
                html += '<div style="border:1px solid var(--surface-border); border-radius:6px; ' +
                    'padding:12px 14px; margin-bottom:12px;">' +
                    '<div style="font-weight:600; margin-bottom:4px;">' + gwEscapeHtml(job.filename) + '</div>' +
                    '<div style="font-size:0.85em; color:var(--text-secondary); margin-bottom:8px;">' +
                    gwEscapeHtml(job.material || 'unknown material') + ' · ' +
                    (job.grams || 0).toFixed(0) + ' g · expires ' +
                    gwEscapeHtml(formatHeldTime(job.expires_at)) + '</div>' +
                    '<ul style="margin:0 0 10px 18px; font-size:0.9em;">' + problems + '</ul>' +
                    '<button class="btn" style="padding:4px 14px; font-size:0.85em;" ' +
                    'onclick="releaseHeldJob(\'' + gwEscapeHtml(job.id) + '\')">Send it now</button> ' +
                    '<button class="btn btn-secondary" style="padding:4px 14px; font-size:0.85em;" ' +
                    'onclick="cancelHeldJob(\'' + gwEscapeHtml(job.id) + '\')">Discard</button>' +
                    '</div>';
            });
            wrap.innerHTML = html;
        })
        .catch(() => {
            wrap.innerHTML = '<div style="color:var(--text-secondary); font-size:0.9em;">' +
                'Could not load held jobs.</div>';
        });
}

function formatHeldTime(iso) {
    if (!iso) return 'soon';
    const when = new Date(iso);
    if (isNaN(when.getTime())) return 'soon';
    return when.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

function releaseHeldJob(id) {
    fetch('/api/gateway/held/' + encodeURIComponent(id) + '/release', { method: 'POST' })
        .then(r => r.json().then(body => ({ ok: r.ok, body })))
        .then(({ ok, body }) => {
            if (ok) {
                showToast('Sent to ' + (body.printer || 'the printer'), 'success');
            } else if (body.problems) {
                // Still blocked. The job stays held, so say what is still wrong
                // rather than a bare failure.
                showToast(body.problems.join(' '), 'error');
            } else {
                showToast(body.error || 'Could not send the job', 'error');
            }
            loadHeldJobs();
        })
        .catch(err => showToast('Could not send the job: ' + err, 'error'));
}

function cancelHeldJob(id) {
    fetch('/api/gateway/held/' + encodeURIComponent(id), { method: 'DELETE' })
        .then(r => r.json().then(body => ({ ok: r.ok, body })))
        .then(({ ok, body }) => {
            showToast(ok ? 'Job discarded' : (body.error || 'Could not discard the job'),
                ok ? 'success' : 'error');
            loadHeldJobs();
        })
        .catch(err => showToast('Could not discard the job: ' + err, 'error'));
}

// escapeHtml guards against a filename or spool name containing markup. These
// strings come from a slicer and from Spoolman, so neither is under our control.
function gwEscapeHtml(value) {
    return String(value === undefined || value === null ? '' : value)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
}
