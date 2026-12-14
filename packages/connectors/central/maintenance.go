package central

import (
	"context"
	"errors"
	"time"
)

func pruneTransientState(vault *Vault, now time.Time) error {
	state, err := vault.View()
	if err != nil {
		return err
	}
	manualTokens := pruneManualTokens(&state, now)
	forms := pruneElicitations(&state, now, "")
	timed, err := pruneTimedCreateAttempts(&state, now)
	if err != nil {
		return err
	}
	if !manualTokens && !forms && !timed {
		return nil
	}
	return vault.Update(func(current *VaultState) error {
		pruneManualTokens(current, now)
		pruneElicitations(current, now, "")
		_, err := pruneTimedCreateAttempts(current, now)
		return err
	})
}

// RunMaintenance prunes expired transient vault state immediately and at each
// interval. Run it once alongside the HTTP server, and stop it before closing
// the vault. It returns nil on cancellation and an error on vault failure.
func (s *Server) RunMaintenance(ctx context.Context, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("central maintenance interval must be positive")
	}
	timer := time.NewTicker(interval)
	defer timer.Stop()
	for ctx.Err() == nil {
		if err := pruneTransientState(s.config.Vault, s.now()); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
		}
	}
	return nil
}
