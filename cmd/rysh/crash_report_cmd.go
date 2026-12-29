// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/rysh-ai/rysh-cli-code/internal/crashreport"
	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// rysh crash-report send <file> (design 154, CRASH-REPORT): sends one report
// the desktop app built and wrote under ~/.rysh/crash-reports/pending, with the
// per-user sign-in, so the app never holds the server key. On 201 the file
// moves to sent/; on anything else it stays in pending/ and the exit is 1.

const crashReportUsage = "usage: rysh crash-report send <file under ~/.rysh/crash-reports/pending>"

// crashReportsDir is the user-level crash report folder the desktop app writes.
func crashReportsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".rysh", "crash-reports"), nil
}

func runCrashReportCmd(args []string) error {
	dir, err := crashReportsDir()
	if err != nil {
		return err
	}
	return crashReportCmd(args, dir, productLoginDir, os.Stdout)
}

func crashReportCmd(args []string, dir string, loginDir func() (string, error), out io.Writer) error {
	if len(args) != 2 || args[0] != "send" {
		return errors.New(progname.Rewrite(crashReportUsage))
	}
	conn := crashreport.Conn{}
	ld, err := loginDir()
	if err != nil {
		return err
	}
	l, err := productlogin.Load(ld)
	if errors.Is(err, productlogin.ErrNone) {
		return errors.New(progname.Rewrite("not signed in: run rysh login"))
	}
	if err != nil {
		return err
	}
	conn.URL, conn.Key = l.URL, l.APIKey
	res, err := crashreport.Send(context.Background(), conn, dir, args[1])
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "crash report sent (HTTP %d); kept at %s\n", res.Status, res.SentPath)
	return nil
}

// crashReportExitCode is 3 when the server took the report but it could not
// be moved to sent/ (the app must not send it again), else 1.
func crashReportExitCode(err error) int {
	if errors.Is(err, crashreport.ErrSentNotMoved) {
		return 3
	}
	return 1
}

// crashReportsOn is the desktop app's setting, for rysh privacy.
func crashReportsOn() bool {
	dir, err := crashReportsDir()
	return err == nil && crashreport.Enabled(dir)
}
