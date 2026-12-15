// Config del usuario en TOML (D8, §7). Ver config.go para las reglas de
// carga: defaults del diseño, archivo ausente = defaults, archivo presente
// con valores inválidos o claves desconocidas = ERROR CLARO.
package config

// Ejemplo de config.toml con TODAS las claves y sus defaults (los comentarios
// citan la sección del diseño). Copiar a ~/.config/mirlum/mirlum.toml
// y descomentar lo que se quiera personalizar:
//
//	[thresholds]
//	# active_after = "90s"        # §2.1: actividad reciente de la fuente
//	# stale_after = "15m"         # §1.5/E1: ventana de "turno reciente"
//	# tokens_warn = 0            # §1.5: WARNING por consumo (0 = off)
//	# tokens_critical = 0        # §1.5: CRITICAL por presupuesto agotado
//	# cost_warn_usd = 0.0        # §1.5: WARNING por costo (0 = off)
//	# cost_critical_usd = 0.0    # §1.5: CRITICAL por presupuesto agotado
//
//	[status]
//	# active_window = "24h"       # A3: ventana de "agentes activos" en status
//
//	[watcher]
//	# hot_window = "15m"          # §2.5/C3: hot set
//	# reconcile_interval = "60s"  # R11: detección diferida en dirs fríos
//	# reconcile_enabled = true    # D2: la reconciliación es desactivable
//
//	[process]
//	# interval = "15s"            # D3/A2: corroboración con gopsutil
//
//	[retention]
//	# raw_days = 7                # C5/§5: crudo 7 días (se agrega a rollup ANTES de borrarse)
//	# rollup_days = 365           # C5/§5: rollup horario 365 días
//	# outbox_days = 30            # §5: sync_outbox 30 días no enviados
//	# agent_idle_days = 90        # §5: agents sin muestras > 90 días se podan
//	# max_raw_rows = 200000       # §5: compactación al superar N filas
//	# disk_cap_mb = 200           # §5: tope de disco del buffer
//	# compact_interval = "24h"    # §5: compactación nocturna
//
//	[aggregate]
//	# dedup_state_cap = 512            # H1: cap del estado de dedup por fuente
//	# dedup_state_total_cap = 32768    # H1/§9.4: cap GLOBAL del estado (todas las fuentes)
//
//	[resbudget]
//	# rss_max_mb = 50.0           # §9.4/R9: cap RESIDENTE (intacto)
//	# rss_once_max_mb = 46.0      # §9.4/T4: cap PROPIO del one-shot en frío
//	# cpu_idle_percent = 1.0
//	# cpu_storm_percent = 2.0
//	# rss_margin = 1.25
//
//	[privacy]
//	# allowlist_extra = []        # §7: SOLO restringe, nunca amplía
//
//	[log]
//	# level = "info"              # debug|info|warn|error
//	# stderr = false              # además del archivo en datadir
