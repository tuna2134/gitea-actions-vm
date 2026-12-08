package pool

import (
	"testing"

	"gitea-actions-vm/internal/catalog"
)

func TestMatchProfile(t *testing.T) {
	profiles := []catalog.Profile{
		{Name: "small", Labels: []string{"ubuntu-24.04:host", "linux:host"}},
		{Name: "large", Labels: []string{"ubuntu-24.04-large:host"}},
	}
	cases := []struct {
		name   string
		labels []string
		want   string
		ok     bool
	}{
		{name: "bare label", labels: []string{"ubuntu-24.04"}, want: "small", ok: true},
		{name: "host label", labels: []string{"linux:host"}, want: "small", ok: true},
		{name: "case insensitive", labels: []string{"UBUNTU-24.04"}, want: "small", ok: true},
		{name: "second profile", labels: []string{"self-hosted", "ubuntu-24.04-large"}, want: "large", ok: true},
		{name: "no match", labels: []string{"windows-latest"}, ok: false},
		{name: "empty", labels: nil, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile, ok := matchProfile(profiles, tc.labels)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && profile.Name != tc.want {
				t.Fatalf("profile = %q, want %q", profile.Name, tc.want)
			}
		})
	}
}
