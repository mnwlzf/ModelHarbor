package managementauth

import (
	"context"
	"time"
)

func (m *Manager) refreshDueAccount(ctx context.Context, id int64) error {
	unlock, err := m.lock(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	site, access, state, err := m.load(ctx, id)
	if err != nil {
		return err
	}
	if !due(state, time.Now()) || backingOff(state) {
		return nil
	}
	_, err = m.refresh(ctx, id, site, access, state)
	return err
}
