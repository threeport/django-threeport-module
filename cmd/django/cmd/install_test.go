package cmd

import (
	"strings"
	"testing"
)

func TestCheckDelegatedInstallFlags(t *testing.T) {
	tests := []struct {
		name       string
		controlPl  string
		debug      bool
		secretFile string
		wantErr    []string
	}{
		{name: "local install keeps every flag", debug: true, secretFile: "/tmp/config.json"},
		{name: "child with no unsupported flags", controlPl: "child"},
		{name: "child with debug", controlPl: "child", debug: true, wantErr: []string{"--debug"}},
		{name: "child with pull secret", controlPl: "child", secretFile: "/tmp/config.json", wantErr: []string{"--image-pull-secret-file"}},
		{name: "child with both", controlPl: "child", debug: true, secretFile: "/tmp/config.json", wantErr: []string{"--debug", "--image-pull-secret-file"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkDelegatedInstallFlags(tt.controlPl, tt.debug, tt.secretFile)
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
		})
	}
}
