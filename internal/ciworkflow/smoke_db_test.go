package ciworkflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release smokes take a maintenance address that holds a password. Every
// user on a host can read a process's arguments, so scripts/smoke-db.sh may
// hand the address to python3 and the mysql client only through their
// environment (hk 12356). createdb and dropdb still get the PostgreSQL address
// as an argument, as before, so they are not run here.
func TestSmokeDBKeepsThePasswordOutOfArguments(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	for name, body := range map[string]string{
		"python3": "#!/bin/sh\nprintf 'python3 %s\\n' \"$*\" >> \"$ARGV_LOG\"\nexec \"$REAL_PYTHON\" \"$@\"\n",
		"mysql":   "#!/bin/sh\nprintf 'mysql %s\\n' \"$*\" >> \"$ARGV_LOG\"\nprintf 'mysql password %s\\n' \"$MYSQL_PWD\"\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const script = `set -euo pipefail
source ../../scripts/smoke-db.sh
smoke_db_use 'mysql://root:s3cr%40t-pw@127.0.0.1:1/admin'
smoke_db_create one
smoke_db_drop one
smoke_db_url one
smoke_db_host
smoke_db_use 'postgres://root:s3cr%40t-pw@127.0.0.1:1/admin?sslmode=disable'
smoke_db_url one
smoke_db_host
`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH"), "ARGV_LOG=" + argv, "REAL_PYTHON=" + python}
	out, err := cmd.CombinedOutput()
	// Not Fatal: the arguments recorded before a failure are still checked.
	if err != nil {
		t.Errorf("%v:\n%s", err, out)
	}
	logged, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	// Both forms: as written in the address, and decoded.
	for _, secret := range []string{"s3cr%40t-pw", "s3cr@t-pw"} {
		for line := range strings.Lines(string(logged)) {
			if strings.Contains(line, secret) {
				t.Errorf("an argument holds the password: %s", line)
			}
		}
	}
	// The password still arrives: the client gets it decoded, and the built
	// address keeps it.
	for _, want := range []string{
		"mysql password s3cr@t-pw\n",
		"mysql://root:s3cr%40t-pw@127.0.0.1:1/one\n",
		"postgres://root:s3cr%40t-pw@127.0.0.1:1/one?sslmode=disable\n",
		"127.0.0.1\n",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
