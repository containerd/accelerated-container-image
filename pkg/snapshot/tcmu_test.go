/*
   Copyright The Accelerated Container Image Authors

   Licensed under the Apache License, Version 2.0 (the "License");
   you may not use this file except in compliance with the License.
   You may obtain a copy of the License at

       http://www.apache.org/licenses/LICENSE-2.0

   Unless required by applicable law or agreed to in writing, software
   distributed under the License is distributed on an "AS IS" BASIS,
   WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
   See the License for the specific language governing permissions and
   limitations under the License.
*/

package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/containerd/log"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestNewSnapshotterTCMUMaxDataAreaMiB(t *testing.T) {
	tests := []struct {
		name    string
		config  string
		want    int
		wantErr string
	}{
		{name: "omitted", config: `{}`, want: 4},
		{name: "zero", config: `{"tcmuMaxDataAreaMiB":0}`, want: 4},
		{name: "null", config: `{"tcmuMaxDataAreaMiB":null}`, want: 4},
		{name: "explicit default", config: `{"tcmuMaxDataAreaMiB":4}`, want: 4},
		{name: "16 MiB", config: `{"tcmuMaxDataAreaMiB":16}`, want: 16},
		{name: "64 MiB", config: `{"tcmuMaxDataAreaMiB":64}`, want: 64},
		{name: "128 MiB", config: `{"tcmuMaxDataAreaMiB":128}`, want: 128},
		{name: "256 MiB", config: `{"tcmuMaxDataAreaMiB":256}`, want: 256},
		{name: "negative", config: `{"tcmuMaxDataAreaMiB":-1}`, wantErr: "tcmuMaxDataAreaMiB must be between 0 and 2147483647 MiB, got -1"},
		{name: "kernel integer overflow", config: `{"tcmuMaxDataAreaMiB":2147483648}`, wantErr: "tcmuMaxDataAreaMiB must be between 0 and 2147483647 MiB, got 2147483648"},
		{name: "fractional", config: `{"tcmuMaxDataAreaMiB":4.5}`, wantErr: "json: cannot unmarshal number 4.5 into Go struct field BootConfig.tcmuMaxDataAreaMiB of type int"},
		{name: "string", config: `{"tcmuMaxDataAreaMiB":"64"}`, wantErr: "json: cannot unmarshal string into Go struct field BootConfig.tcmuMaxDataAreaMiB of type int"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Decode defaults plus JSON as the service does, with no existing store.
			cfg := DefaultBootConfig()
			cfg.Root = filepath.Join(t.TempDir(), "snapshotter")
			err := json.Unmarshal([]byte(tt.config), cfg)
			if err != nil {
				if err.Error() != tt.wantErr {
					t.Fatalf("json.Unmarshal() error = %q, want %q", err.Error(), tt.wantErr)
				}
				return
			}

			sn, err := NewSnapshotter(cfg)
			if err == nil {
				t.Cleanup(func() {
					if err := sn.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			if tt.wantErr != "" {
				// Invalid configuration must fail before creating metadata or directories.
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("NewSnapshotter() error = %v, want %q", err, tt.wantErr)
				}
				if _, err := os.Stat(cfg.Root); !os.IsNotExist(err) {
					t.Fatalf("invalid configuration created a snapshotter root: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}

			// Each instance captures its setting independently of later config changes.
			cfg.TCMUMaxDataAreaMiB = 1
			if got := sn.(*snapshotter).tcmuMaxDataAreaMiB; got != tt.want {
				t.Fatalf("snapshotter tcmuMaxDataAreaMiB = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestNewSnapshotterTCMUMaxDataAreaMiBZeroValue(t *testing.T) {
	// Existing Go callers can construct BootConfig without the new field.
	cfg := &BootConfig{Root: t.TempDir()}
	sn, err := NewSnapshotter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sn.Close(); err != nil {
			t.Error(err)
		}
	})
	if got := sn.(*snapshotter).tcmuMaxDataAreaMiB; got != 4 {
		t.Fatalf("zero-value tcmuMaxDataAreaMiB = %d, want 4", got)
	}
}

func TestAttachDeviceRejectsInvalidTCMUMaxDataAreaMiB(t *testing.T) {
	// Reject invalid direct callers before touching the host's configfs hierarchy.
	params := NewAttachDeviceParams("invalid-data-area", -1, "config.json", "init-debug.log", false, -1)
	dev, err := AttachDevice(context.Background(), params)
	const wantErr = "tcmuMaxDataAreaMiB must be between 0 and 2147483647 MiB, got -1"
	if err == nil || err.Error() != wantErr || dev != "" {
		t.Fatalf("AttachDevice() = (%q, %v), want (%q, %q)", dev, err, "", wantErr)
	}
}

func TestSetTCMUMaxDataAreaMiB(t *testing.T) {
	tests := []struct {
		name          string
		requested     int
		readback      string
		missing       bool
		readbackIsDir bool
		controlIsDir  bool
		wantWarning   string
		wantErr       string
	}{
		{name: "default", requested: 4, readback: "4\n"},
		{name: "64 MiB", requested: 64, readback: "64\n"},
		{name: "128 MiB", requested: 128, readback: "128\n"},
		{name: "clamped", requested: 64, readback: "16\n", wantWarning: "requested 64 MiB, effective 16 MiB"},
		{name: "larger than requested", requested: 64, readback: "128\n", wantWarning: "requested 64 MiB, effective 128 MiB"},
		{name: "zero readback", requested: 64, readback: "0\n", wantErr: "invalid TCMU data area"},
		{name: "negative readback", requested: 64, readback: "-1\n", wantErr: "invalid TCMU data area"},
		{name: "malformed readback", requested: 64, readback: "invalid\n", wantErr: "invalid TCMU data area"},
		{name: "legacy kernel default", requested: 4, missing: true, wantWarning: "kernel may ignore this setting"},
		{name: "legacy kernel custom size", requested: 64, missing: true, wantWarning: "kernel may ignore this setting"},
		{name: "unreadable readback", requested: 64, readbackIsDir: true, wantErr: "failed to read TCMU data area"},
		{name: "control write failure", requested: 64, readback: "64\n", controlIsDir: true, wantErr: "failed to set TCMU data area"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use real files with a preset kernel response to model success and clamping.
			target := t.TempDir()
			attrib := filepath.Join(target, "attrib")
			if err := os.Mkdir(attrib, 0700); err != nil {
				t.Fatal(err)
			}
			if tt.readbackIsDir {
				if err := os.Mkdir(filepath.Join(attrib, "max_data_area_mb"), 0700); err != nil {
					t.Fatal(err)
				}
			} else if !tt.missing {
				if err := os.WriteFile(filepath.Join(attrib, "max_data_area_mb"), []byte(tt.readback), 0600); err != nil {
					t.Fatal(err)
				}
			}
			control := filepath.Join(target, "control")
			if tt.controlIsDir {
				if err := os.Mkdir(control, 0700); err != nil {
					t.Fatal(err)
				}
			}

			// Capture logs per device so fallback and effective capacity remain observable.
			logger, hook := logtest.NewNullLogger()
			ctx := log.WithLogger(context.Background(), logrus.NewEntry(logger))
			err := setTCMUMaxDataAreaMiB(ctx, target, tt.requested)
			entries := hook.AllEntries()
			if tt.wantWarning != "" {
				// Capacity adjustments preserve attachment and identify the affected device.
				if len(entries) != 1 || entries[0].Level != logrus.WarnLevel {
					t.Fatalf("logs = %v, want one warning", entries)
				}
				entry := entries[0]
				for _, text := range []string{target, fmt.Sprintf("requested %d MiB", tt.requested), tt.wantWarning} {
					if !strings.Contains(entry.Message, text) {
						t.Fatalf("warning = %q, want %q", entry.Message, text)
					}
				}
				if tt.missing {
					cause, ok := entry.Data[logrus.ErrorKey].(error)
					if !ok || !os.IsNotExist(cause) {
						t.Fatalf("warning error = %v, want the missing-attribute error", entry.Data[logrus.ErrorKey])
					}
					if !strings.Contains(entry.Message, "continuing without size verification") {
						t.Fatalf("warning = %q, want an unverified-size warning", entry.Message)
					}
				} else if !strings.Contains(entry.Message, "continuing with effective size") {
					t.Fatalf("warning = %q, want the effective-size fallback", entry.Message)
				}
			} else {
				for _, entry := range entries {
					if entry.Level == logrus.WarnLevel {
						t.Fatalf("unexpected warning: %s", entry.Message)
					}
				}
			}
			if tt.wantErr != "" {
				// Invalid or unreadable responses must still fail configuration.
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("setTCMUMaxDataAreaMiB() error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(control)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf("max_data_area_mb=%d", tt.requested); string(data) != want {
				t.Fatalf("control = %q, want %q", data, want)
			}
		})
	}
}
