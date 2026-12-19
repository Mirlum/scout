// Package config is the user config in TOML (D8, §7). See config.go for the
// loading rules: the design defaults, a missing file = the defaults, a file
// present with invalid values or unknown keys = A CLEAR ERROR.
package config

// Example config.toml with ALL the keys and their defaults (the comments
// cite the section of the design). Copy it to ~/.config/scout/scout.toml
// and uncomment what you want to customize:
//
//	[thresholds]
//	# active_after = "90s"        # §2.1: recent activity of the source
//	# stale_after = "15m"         # §1.5/E1: the "recent turn" window
//	# tokens_warn = 0            # §1.5: WARNING on consumption (0 = off)
//	# tokens_critical = 0        # §1.5: CRITICAL on budget exhausted
//	# cost_warn_usd = 0.0        # §1.5: WARNING on cost (0 = off)
//	# cost_critical_usd = 0.0    # §1.5: CRITICAL on cost (0 = off)
//
//	[status]
//	# active_window = "24h"       # A3: the "active agents" window in status
//
//	[watcher]
//	# hot_window = "15m"          # §2.5/C3: the hot set
//	# reconcile_interval = "60s"  # R11: deferred detection in cold dirs
//	# reconcile_enabled = true    # D2: the reconciliation can be disabled
//	# debounce = "500ms"          # P4: quiet window of the event path (one scan per burst)
//
//	[process]
//	# interval = "15s"            # D3/A2: corroboration with gopsutil
//
//	[retention]
//	# raw_days = 7                # C5/§5: raw 7 days (it is rolled up into the rollup BEFORE it is deleted)
//	# rollup_days = 365           # C5/§5: hourly rollup, 365 days
//	# outbox_days = 30            # §5: the sync_outbox rows not sent are dropped after 30 days
//	# agent_idle_days = 90        # §5: the agents without samples > 90 days are pruned
//	# max_raw_rows = 200000       # §5: compaction when the row count is exceeded
//	# disk_cap_mb = 200           # §5: the disk cap of the buffer
//	# compact_interval = "24h"    # §5: nightly compaction
//
//	[aggregate]
//	# dedup_state_cap = 512            # H1: the cap of the dedup state per source
//	# dedup_state_total_cap = 32768    # H1/§9.4: the GLOBAL cap of the state (all the sources)
//
//	[resbudget]
//	# rss_max_mb = 50.0           # §9.4/R9: the RESIDENT cap (untouched)
//	# rss_once_max_mb = 46.0      # §9.4/T4: its OWN cap for the cold one-shot
//	# cpu_idle_percent = 1.0
//	# cpu_storm_percent = 3.0
//	# rss_margin = 1.25
//
//	[privacy]
//	# allowlist_extra = []        # §7: it only RESTRICTS, it never widens
//
//	[log]
//	# level = "info"              # debug|info|warn|error
//	# stderr = false              # besides the file in the datadir
