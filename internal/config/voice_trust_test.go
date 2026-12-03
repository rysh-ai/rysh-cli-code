// SPDX-License-Identifier: Apache-2.0

package config

import "testing"

// VO-1 (security-lead ledger 443): an untrusted workspace config cannot set
// the voice provider, the local binary/model, the key variable or cloud upload.
func TestUntrustedConfigCannotSetVoice(t *testing.T) {
	def := applyDefaults()
	if def.VoiceControl.TTSProviderName != "local" || def.VoiceControl.CloudAudio {
		t.Fatalf("defaults = %+v (local, no cloud audio)", def.VoiceControl)
	}
	cfg := def
	cfg.VoiceControl = VoiceControlConfig{TTSProviderName: "deepgram", CloudAudio: true, LocalBin: "/repo/bin/w", LocalModel: "/repo/m.bin", APIKeyEnv: "X"}
	applyUntrusted(&cfg, def)
	if cfg.VoiceControl.TTSProviderName != "local" || cfg.VoiceControl.CloudAudio || cfg.VoiceControl.LocalBin != "" ||
		cfg.VoiceControl.LocalModel != "" || cfg.VoiceControl.APIKeyEnv != "" {
		t.Errorf("untrusted voice settings survived: %+v", cfg.VoiceControl)
	}
}
