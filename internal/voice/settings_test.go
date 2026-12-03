// SPDX-License-Identifier: Apache-2.0

package voice

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// VO (security-lead ledger 443 VO-1..VO-4): local by default, cloud only by
// opt-in, keys by name, a validated local binary, a private recording, and a
// transcript cleaned of control characters.

func fakeWhisper(t *testing.T, out string) (bin, model, argvFile string) {
	t.Helper()
	dir := t.TempDir()
	argvFile = filepath.Join(dir, "argv")
	bin = filepath.Join(dir, "whisper-cli")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + argvFile + "'\nprintf '" + out + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	model = filepath.Join(dir, "ggml-base.bin")
	if err := os.WriteFile(model, []byte("model"), 0o600); err != nil {
		t.Fatal(err)
	}
	return bin, model, argvFile
}

func wav(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "rec.wav")
	if err := os.WriteFile(p, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLocalIsTheDefaultAndRunsTheCLI(t *testing.T) {
	// The fake whisper is a #! script with the exec bit, which local_bin
	// requires (VO-1); Windows execs neither (G10).
	wintest.NeedScriptExec(t)
	bin, model, argvFile := fakeWhisper(t, " hello\\033[31m world\\a\\n")
	tr, err := New(Settings{LocalBin: bin, LocalModel: model, Language: "en"})
	if err != nil {
		t.Fatal(err)
	}
	if tr.Name() != "local" {
		t.Fatalf("default provider = %q", tr.Name())
	}
	audio := wav(t)
	text, err := tr.Transcribe(context.Background(), audio)
	if err != nil {
		t.Fatal(err)
	}
	// Control characters are dropped (VO-4); what is left is plain text.
	if text != "hello[31m world" {
		t.Errorf("transcript = %q (control characters must be stripped, VO-4)", text)
	}
	argv, _ := os.ReadFile(argvFile)
	got := strings.Split(strings.TrimSpace(string(argv)), "\n")
	want := []string{"-m", model, "-f", audio, "-nt", "-np", "-l", "en"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("argv = %q, want %q", got, want)
	}
}

func TestLocalBinaryIsValidated(t *testing.T) { // VO-1
	// The fake whisper is a #! script with the exec bit, which local_bin
	// requires (VO-1); Windows execs neither (G10).
	wintest.NeedScriptExec(t)
	bin, model, _ := fakeWhisper(t, "x")
	link := filepath.Join(t.TempDir(), "whisper-link")
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	notExec := filepath.Join(t.TempDir(), "whisper-noexec")
	_ = os.WriteFile(notExec, []byte("#!/bin/sh\n"), 0o644)
	wt := t.TempDir()
	_ = os.Mkdir(filepath.Join(wt, ".git"), 0o755)
	inWorktree := filepath.Join(wt, "tools", "whisper-cli")
	_ = os.MkdirAll(filepath.Dir(inWorktree), 0o755)
	_ = os.WriteFile(inWorktree, []byte("#!/bin/sh\n"), 0o755)
	for name, b := range map[string]string{"relative": "bin/whisper", "symlink": link, "not executable": notExec, "inside a worktree": inWorktree, "missing": "/nonexistent/whisper-cli"} {
		if _, err := New(Settings{LocalBin: b, LocalModel: model}); err == nil {
			t.Errorf("%s binary accepted", name)
		}
	}
	if _, err := New(Settings{LocalBin: bin}); err == nil || !strings.Contains(err.Error(), "local_model") {
		t.Errorf("no model: %v", err)
	}
}

func TestCloudNeedsOptInAndAKeyByName(t *testing.T) {
	for _, p := range []string{"deepgram", "whisper", "openai"} {
		if _, err := New(Settings{Provider: p, APIKey: "synthetic"}); err == nil || !strings.Contains(err.Error(), "cloud_audio") {
			t.Errorf("%s without cloud_audio: %v", p, err)
		}
	}
	t.Setenv("RYSH_TEST_DG_KEY", "")
	if _, err := New(Settings{Provider: "deepgram", CloudAudio: true, APIKeyEnv: "RYSH_TEST_DG_KEY"}); err == nil || !strings.Contains(err.Error(), "RYSH_TEST_DG_KEY") {
		t.Errorf("empty key env: %v", err)
	}
	t.Setenv("RYSH_TEST_DG_KEY", "synthetic")
	tr, err := New(Settings{Provider: "deepgram", CloudAudio: true, APIKeyEnv: "RYSH_TEST_DG_KEY"})
	if err != nil || tr.Name() != "deepgram" {
		t.Fatalf("opted-in deepgram: %v", err)
	}
}

func TestCleanTranscript(t *testing.T) { // VO-4
	in := "ls\r\nrm -rf /\x1b[2J\x9b31m\x07 done\u202e"
	got := CleanTranscript(in)
	if strings.ContainsAny(got, "\r\n\x1b\x07\u202e") || strings.IndexByte(got, 0x9b) >= 0 {
		t.Errorf("not cleaned: %q", got)
	}
	if got != "ls rm -rf /[2J31m done" {
		t.Errorf("cleaned = %q", got)
	}
}

func TestPrivateTempFile(t *testing.T) { // VO-2
	p, cleanup, err := PrivateTempFile(".wav")
	if err != nil {
		t.Fatal(err)
	}
	di, _ := os.Stat(filepath.Dir(p))
	fi, _ := os.Stat(p)
	if wintest.PermDiffers(t, di.Mode(), 0o700) || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("dir %v file %v", di.Mode().Perm(), fi.Mode().Perm())
	}
	cleanup()
	if _, err := os.Stat(filepath.Dir(p)); !os.IsNotExist(err) {
		t.Error("cleanup left the private dir")
	}
}

// A relative local_bin that exists and is executable is still refused (VO-1):
// it would resolve against whatever directory rysh runs in.
func TestRelativeLocalBinRefusedEvenWhenItExists(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "whisper-cli"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, model, _ := fakeWhisper(t, "x")
	t.Chdir(dir)
	if _, err := New(Settings{LocalBin: "whisper-cli", LocalModel: model}); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative local_bin: %v", err)
	}
}

// A non-WAV upload is converted by ffmpeg into a private file that is removed
// after transcription (VO-2).
func TestNonWAVIsConvertedAndTheCopyRemoved(t *testing.T) {
	// The fake whisper is a #! script with the exec bit, which local_bin
	// requires (VO-1); Windows execs neither (G10).
	wintest.NeedScriptExec(t)
	bin, model, _ := fakeWhisper(t, "hi")
	dir := t.TempDir()
	outRec := filepath.Join(dir, "ffmpeg-out")
	ff := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\nfor last; do :; done\nprintf '%s' \"$last\" > '" + outRec + "'\nprintf 'RIFF' > \"$last\"\n"
	if err := os.WriteFile(ff, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	tr, err := New(Settings{LocalBin: bin, LocalModel: model, FFmpegBin: ff})
	if err != nil {
		t.Fatal(err)
	}
	in := filepath.Join(t.TempDir(), "rec.webm")
	_ = os.WriteFile(in, []byte("webm"), 0o600)
	if text, err := tr.Transcribe(context.Background(), in); err != nil || text != "hi" {
		t.Fatalf("transcribe: %q %v", text, err)
	}
	conv, _ := os.ReadFile(outRec)
	if len(conv) == 0 || !strings.Contains(filepath.Base(filepath.Dir(string(conv))), "rysh-voice-") {
		t.Fatalf("ffmpeg wrote %q, not a private copy", conv)
	}
	if _, err := os.Stat(filepath.Dir(string(conv))); !os.IsNotExist(err) {
		t.Errorf("the converted copy's private dir %s was not removed", filepath.Dir(string(conv)))
	}
}
