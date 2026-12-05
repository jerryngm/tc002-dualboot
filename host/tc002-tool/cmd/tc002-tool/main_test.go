package main

import "testing"

// H2: flags after a positional IP used to be silently dropped.
func TestResolveHostRejectsTrailingFlagsAndExtraPositionals(t *testing.T) {
	cases := []struct {
		name    string
		flag    string
		args    []string
		want    string
		wantErr bool
	}{
		{name: "flag host", flag: "10.0.0.2", want: "10.0.0.2"},
		{name: "positional", args: []string{"10.0.0.2"}, want: "10.0.0.2"},
		{name: "none", want: ""},
		{name: "trailing flag", args: []string{"10.0.0.2", "--unlock-ram"}, wantErr: true},
		{name: "trailing single dash", args: []string{"10.0.0.2", "-yes"}, wantErr: true},
		{name: "two positionals", args: []string{"10.0.0.2", "10.0.0.3"}, wantErr: true},
		{name: "flag host plus trailing flag", flag: "10.0.0.2", args: []string{"--skip-reboot"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveHost(tc.flag, tc.args)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestRunExitsWithUsageErrorForFlagsAfterPositionalIP(t *testing.T) {
	for _, args := range [][]string{
		{"plan", "10.0.0.2", "--unlock-ram", "--keep-ram"},
		{"install", "10.0.0.2", "--unlock-ram"},
		{"install", "10.0.0.2", "--skip-reboot"},
		{"status", "10.0.0.2", "10.0.0.3"},
		{"ramlog-dump", "10.0.0.2", "--json"},
	} {
		if rc := run(args); rc != 2 {
			t.Fatalf("run(%v) = %d, want 2 (usage error before any connection)", args, rc)
		}
	}
}
