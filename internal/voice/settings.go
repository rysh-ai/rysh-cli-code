// SPDX-License-Identifier: Apache-2.0

package voice

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// settings.go — VO (design out/vo-design.md; security-lead ledger 443). Voice
// transcription is LOCAL by default: the whisper.cpp command-line program runs
// on the recording and nothing goes on the network. Deepgram or OpenAI run only
// when the owner has set voice_control.cloud_audio: true, with the key read by
// its environment variable NAME.
//
//   - VO-1 local_bin is an absolute path to a regular, non-symlink executable
//     outside any git work tree, or whisper-cli found on PATH; the settings
//     themselves are honoured only from a trusted config (config's workspace
//     trust resets them otherwise);
//   - VO-2 recordings live in a private 0700 directory as 0600 files and are
//     removed after transcription either way;
//   - VO-4 the transcript is cleaned of control characters before it lands, and
//     the caller never submits it.

// Settings are the voice transcription settings.
type Settings struct {
	Provider   string // "" | "local" (default) | "deepgram" | "whisper" | "openai"
	APIKey     string // literal key (works, but rysh warns: prefer APIKeyEnv)
	APIKeyEnv  string // the environment variable that holds the key
	Language   string // optional BCP-47 hint
	LocalBin   string // whisper.cpp CLI; "" = whisper-cli on PATH
	LocalModel string // ggml model file for the local CLI
	CloudAudio bool   // the owner's opt-in to send audio to a cloud provider
	FFmpegBin  string // for converting a non-WAV upload; "" = ffmpeg on PATH
}

// IsCloud reports whether the settings send audio to a vendor.
func (s Settings) IsCloud() bool {
	switch strings.ToLower(strings.TrimSpace(s.Provider)) {
	case "", "local":
		return false
	}
	return true
}

// Where says where audio goes, for the footer and the web status.
func (s Settings) Where() string {
	if !s.IsCloud() {
		return "local (whisper.cpp on this machine)"
	}
	return strings.ToLower(strings.TrimSpace(s.Provider)) + " (cloud)"
}

// New builds the transcriber the settings allow, or says why not.
func New(s Settings) (Transcriber, error) {
	p := strings.ToLower(strings.TrimSpace(s.Provider))
	if p == "" || p == "local" {
		bin, err := validateLocalBin(s.LocalBin)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(s.LocalModel) == "" {
			return nil, errors.New("voice: local transcription needs voice_control.local_model (a whisper.cpp ggml model file)")
		}
		if fi, err := os.Stat(s.LocalModel); err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("voice: voice_control.local_model %s is not a readable model file", s.LocalModel)
		}
		return &localTranscriber{bin: bin, model: s.LocalModel, language: s.Language, ffmpeg: s.FFmpegBin}, nil
	}
	if !s.CloudAudio {
		return nil, fmt.Errorf("voice: audio would go to %s; set voice_control.cloud_audio: true to allow it, or use tts_provider_name: local", p)
	}
	key := s.APIKey
	if name := strings.TrimSpace(s.APIKeyEnv); name != "" {
		key = os.Getenv(name)
		if strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("voice: the key variable %s (voice_control.api_key_env) is empty", name)
		}
	}
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("voice: no key: set voice_control.api_key_env to the variable that holds it")
	}
	return NewTranscriber(p, key, s.Language)
}

// validateLocalBin applies VO-1 to a configured binary; "" finds whisper-cli.
func validateLocalBin(bin string) (string, error) {
	if strings.TrimSpace(bin) == "" {
		p, err := exec.LookPath("whisper-cli")
		if err != nil {
			return "", errors.New("voice: whisper-cli is not on PATH: install whisper.cpp, or set voice_control.local_bin")
		}
		return p, nil
	}
	if !filepath.IsAbs(bin) {
		return "", fmt.Errorf("voice: voice_control.local_bin must be an absolute path, not %q", bin)
	}
	fi, err := os.Lstat(bin)
	switch {
	case err != nil:
		return "", fmt.Errorf("voice: voice_control.local_bin %s: %v", bin, err)
	case fi.Mode()&os.ModeSymlink != 0:
		return "", fmt.Errorf("voice: voice_control.local_bin %s is a symlink; name the real file", bin)
	case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
		return "", fmt.Errorf("voice: voice_control.local_bin %s is not an executable file", bin)
	}
	for d := filepath.Dir(bin); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return "", fmt.Errorf("voice: voice_control.local_bin %s is inside a git work tree (%s); use a binary outside it", bin, d)
		}
		if parent := filepath.Dir(d); parent == d {
			break
		}
	}
	return bin, nil
}

type localTranscriber struct {
	bin, model, language, ffmpeg string
}

func (l *localTranscriber) Name() string { return "local" }

func (l *localTranscriber) Transcribe(ctx context.Context, audioPath string) (string, error) {
	in := audioPath
	if !strings.EqualFold(filepath.Ext(audioPath), ".wav") {
		ff := l.ffmpeg
		if ff == "" {
			p, err := exec.LookPath("ffmpeg")
			if err != nil {
				return "", errors.New("voice: local transcription reads WAV; install ffmpeg to convert this recording")
			}
			ff = p
		}
		out, cleanup, err := PrivateTempFile(".wav")
		if err != nil {
			return "", err
		}
		defer cleanup()
		_ = os.Remove(out) // ffmpeg creates it
		if b, err := exec.CommandContext(ctx, ff, "-hide_banner", "-loglevel", "error", "-i", audioPath,
			"-ar", "16000", "-ac", "1", "-y", out).CombinedOutput(); err != nil {
			return "", fmt.Errorf("voice: converting the recording failed: %v (%s)", err, CleanTranscript(string(b)))
		}
		in = out
	}
	args := []string{"-m", l.model, "-f", in, "-nt", "-np"}
	if l.language != "" {
		args = append(args, "-l", l.language)
	}
	b, err := exec.CommandContext(ctx, l.bin, args...).Output()
	if err != nil {
		return "", fmt.Errorf("voice: whisper-cli failed: %v", err)
	}
	return CleanTranscript(string(b)), nil
}

// CleanTranscript drops control characters (C0, C1, DEL, bidi overrides,
// invalid bytes),
// turns line breaks and tabs into spaces, and collapses spaces (VO-4): a
// transcript can never carry an escape sequence or an Enter into a pane.
func CleanTranscript(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteRune(' ')
		case r == utf8.RuneError: // an invalid byte, e.g. a raw 0x9b (8-bit CSI)
		case unicode.IsControl(r), r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F:
		default:
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// PrivateTempFile makes a 0600 file in a fresh 0700 directory (VO-2); cleanup
// removes both.
func PrivateTempFile(ext string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "rysh-voice-")
	if err != nil {
		return "", func() {}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, err
	}
	p := filepath.Join(dir, "recording"+ext)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", func() {}, err
	}
	_ = f.Close()
	return p, func() { _ = os.RemoveAll(dir) }, nil
}

// removeRecording deletes a recording and, when it sits in one of
// PrivateTempFile's directories, that directory too (VO-2).
func removeRecording(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
	if dir := filepath.Dir(path); strings.HasPrefix(filepath.Base(dir), "rysh-voice-") {
		_ = os.RemoveAll(dir)
	}
}
