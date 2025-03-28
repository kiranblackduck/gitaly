// Package main is used to generate the JUnit test data files in this directory, via
// 	gotestsum --rerun-fails --packages ./... --junitfile foo.junit ./...
package main

import (
	"errors"
	"os"
	"testing"
)

func TestFlakyTopLevel(t *testing.T) {
	sentinel := "/tmp/flaky-top-level-sentinel"

	if _, err := os.Stat(sentinel); errors.Is(err, os.ErrNotExist) {
		// Create and flake
		if _, err := os.Create(sentinel); err != nil {
			t.Fatal(err)
		}
		t.Fail()
	} else if err == nil {
		// Delete the file. Don't flake.
		if err := os.Remove(sentinel); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFlakyTableTest(t *testing.T) {
	for _, tc := range []struct {
		name string
	}{
		{
			name: "test-one",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sentinel := "/tmp/flaky-table-test-sentinel"

			if _, err := os.Stat(sentinel); errors.Is(err, os.ErrNotExist) {
				// Create and flake
				if _, err := os.Create(sentinel); err != nil {
					t.Fatal(err)
				}
				t.Fail()
			} else if err == nil {
				// Delete the file. Don't flake.
				if err := os.Remove(sentinel); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
