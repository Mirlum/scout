package daemon

import (
	"github.com/mirlum/scout-contract/contract"

	"github.com/mirlum/scout/internal/aggregate"
	"github.com/mirlum/scout/internal/config"
)

func budgetFor(c config.Config) aggregate.Budget {
	return aggregate.Budget{
		WindowMS:       c.Status.ActiveWindow.DurationMs(),
		WarningTokens:  c.Thresholds.TokensWarn,
		CriticalTokens: c.Thresholds.TokensCritical,
		WarningCost:    c.Thresholds.CostWarnUSD,
		CriticalCost:   c.Thresholds.CostCriticalUSD,
	}
}

func (d *Daemon) getConfig() config.Config {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.cfg
}

func (d *Daemon) getBudget() aggregate.Budget {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.budget
}

func (d *Daemon) setConfig(c config.Config) {
	d.cfgMu.Lock()
	d.cfg = c
	d.budget = budgetFor(c)
	d.cfgMu.Unlock()
}

// configRevision reports the applied configuration revision. It reloads the
// file so a manual local edit (content hash mismatch) is visible as drift in
// the heartbeat even before the daemon restarts.
func (d *Daemon) configRevision() uint64 {
	if d.configPath != "" {
		if c, err := config.Load(d.configPath); err == nil {
			return c.Revision()
		}
	}
	return d.getConfig().Revision()
}

func (d *Daemon) capabilities() []contract.TaskCapability {
	return d.getConfig().Capabilities()
}
