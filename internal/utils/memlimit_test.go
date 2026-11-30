package utils

import (
	"errors"
	"io/fs"
	"testing"
)

func TestCgroupMemoryLimit(t *testing.T) {
	file := func(content string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if p != cgroupMemoryMax {
				t.Fatalf("read %s, want %s", p, cgroupMemoryMax)
			}
			return []byte(content), nil
		}
	}
	missing := func(string) ([]byte, error) { return nil, fs.ErrNotExist }
	noEnv := func(string) string { return "" }
	userLimit := func(k string) string {
		if k == "GOMEMLIMIT" {
			return "10GiB"
		}
		return ""
	}

	for _, c := range []struct {
		name     string
		getenv   func(string) string
		readFile func(string) ([]byte, error)
		want     int64
		ok       bool
	}{
		{"16 GiB limit", noEnv, file("17179869184\n"), 14602888806, true},
		{"no limit", noEnv, file("max\n"), 0, false},
		{"no cgroup file", noEnv, missing, 0, false},
		{"unreadable", noEnv, func(string) ([]byte, error) { return nil, errors.New("denied") }, 0, false},
		{"garbage", noEnv, file("lots"), 0, false},
		{"GOMEMLIMIT wins", userLimit, file("17179869184\n"), 0, false},
	} {
		got, ok := CgroupMemoryLimit(c.getenv, c.readFile)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %d, %v; want %d, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
