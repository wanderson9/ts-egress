package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ts-egress/internal/setup"
)

func TestInvalidRecoveryFlagsLeaveStateUntouched(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"standalone", []string{"-recover-admins", "person@example.test"}},
		{"disabled", []string{"-recover-admin=false", "-recover-admins=person@example.test"}},
		{"empty", []string{"-recover-admin", "-recover-admins="}},
		{"blank", []string{"-recover-admin", "-recover-admins", "  "}},
		{"empty entry", []string{"-recover-admin", "-recover-admins", "person@example.test, "}},
		{"duplicate flag", []string{"-recover-admin", "-recover-admins=a", "-recover-admins=b"}},
		{"too many", []string{"-recover-admin", "-recover-admins", strings.Repeat("a,", 50) + "b"}},
		{"positional", []string{"--", "-recover-admin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := filepath.Join(t.TempDir(), "unopened")
			flags := flag.NewFlagSet("ts-egress", flag.ContinueOnError)
			flags.SetOutput(io.Discard)
			args := append([]string{"-state-dir", state, "-setup", "invalid"}, tc.args...)
			if err := run(flags, args); err == nil {
				t.Fatal("accepted invalid recovery flags")
			}
			if _, err := os.Stat(state); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected state directory to remain absent, got %v", err)
			}
		})
	}
}

func TestRecoveryFlagsPreserveOrReplaceAdministrators(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"omitted", nil, []string{"initial@example.test"}},
		{"replacement", []string{"-recover-admins", "first@example.test, second@example.test "}, []string{"first@example.test", "second@example.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := t.TempDir()
			store, err := setup.Open(state)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.RecoverAdmin("original password", []string{"initial@example.test"}); err != nil {
				t.Fatal(err)
			}
			original := store.Get().PasswordHash
			args := append([]string{"-state-dir", state, "-recover-admin"}, tc.args...)
			in, out, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			if _, err := out.WriteString("replacement password\n"); err != nil {
				t.Fatal(err)
			}
			out.Close()
			stdin := os.Stdin
			defer func() { os.Stdin = stdin }()
			os.Stdin = in
			if err := run(flag.NewFlagSet("ts-egress", flag.ContinueOnError), args); err != nil {
				t.Fatal(err)
			}
			reopened, err := setup.Open(state)
			if err != nil {
				t.Fatal(err)
			}
			got := reopened.Get()
			if got.PasswordHash == original || got.OpenAccess || !slices.Equal(got.Admins, tc.want) {
				t.Fatalf("recovery did not reset password and retain intended access, admins %v", got.Admins)
			}
		})
	}
}
