package main

import (
	"os"
	"reflect"
	"testing"
)

func TestEnvList(t *testing.T) {
	tests := []struct {
		name  string
		value string
		set   bool
		want  []string
	}{
		{name: "unset", set: false, want: nil},
		{name: "empty", value: "", set: true, want: nil},
		{name: "single", value: "ghcr-pull", set: true, want: []string{"ghcr-pull"}},
		{name: "multiple trimmed", value: " ghcr-pull , regcred ,, other ", set: true, want: []string{"ghcr-pull", "regcred", "other"}},
		{name: "only separators", value: " , , ", set: true, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.Unsetenv("PLUGIN_REGISTRY_AUTH_SECRETS"); err != nil {
				t.Fatalf("unset env: %v", err)
			}
			if tt.set {
				t.Setenv("PLUGIN_REGISTRY_AUTH_SECRETS", tt.value)
			}
			got := envList("PLUGIN_REGISTRY_AUTH_SECRETS")
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("envList() = %v, want %v", got, tt.want)
			}
		})
	}
}
