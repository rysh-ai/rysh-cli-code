// SPDX-License-Identifier: Apache-2.0

package actors

// OWNER-SYNC (design 155 section 3a), the daemon side: a channel block marked
// owner_sync has exactly one owner, the profile says who, and nobody the
// previous owner stands for gets in.

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// syncChannelOwner resets the store to cc's owner. An error is kept: the
// channel is not started until a later spawn clears it (ownerSyncErr).
func (h *HumanoidActor) syncChannelOwner(channelType string, cc msg.ChannelConfig) {
	delete(h.ownerSyncErrs, channelType)
	err := errors.New("owner_sync needs exactly one owner in the allowlist")
	if len(cc.Allowlist) == 1 {
		err = h.pairing.SyncOwner(h.name, channelType, cc.Allowlist[0])
	}
	if err == nil {
		return
	}
	slog.Error("humanoid: owner not synced, channel stays off", "name", h.name, "channel", channelType, "err", err)
	if h.ownerSyncErrs == nil {
		h.ownerSyncErrs = make(map[string]error)
	}
	h.ownerSyncErrs[channelType] = err
}

// ownerSyncErr is why channelType must not start, or nil.
func (h *HumanoidActor) ownerSyncErr(channelType string) error {
	if err := h.ownerSyncErrs[channelType]; err != nil {
		return fmt.Errorf("%s: the owner could not be set, so the channel is not started: %w", channelType, err)
	}
	return nil
}

// restoredContacts corrects a humanoid's recorded contacts before a new daemon
// starts them. The record holds the allowlist of the last spawn, and the
// profile may name another owner since: an owner_sync channel takes its owner
// from the profile, and is left out when the profile no longer has it.
func (r *HumanoidRegistryActor) restoredContacts(name string, contacts map[string]msg.ChannelConfig) map[string]msg.ChannelConfig {
	var profile map[string]msg.ChannelConfig
	def, err := parseHumanoidFile(filepath.Join(r.cfg.RyshDir, "humanoids", name), nil)
	if err == nil {
		profile = def.Contacts
	}
	out := make(map[string]msg.ChannelConfig, len(contacts))
	for channelType, cc := range contacts {
		now := profile[channelType]
		switch {
		case now.OwnerSync:
			cc.OwnerSync, cc.Allowlist, cc.PairingPolicy = true, now.Allowlist, now.PairingPolicy
		case cc.OwnerSync:
			slog.Warn("humanoid-registry: owner_sync channel not restored, the profile does not name its owner",
				"name", name, "channel", channelType, "err", err)
			continue
		}
		out[channelType] = cc
	}
	return out
}
