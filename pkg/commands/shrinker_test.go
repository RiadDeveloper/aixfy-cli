package commands

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
)

// resolveShrinkers pins the shrinker choice: flags win, then the
// aixfy.yml settings, then the forced R8 for Xtend/Kotlin projects
// (their runtimes are too large to ship unshrunk). An explicit
// R8: false in the yml does not opt a Kotlin/Xtend project out —
// the forced shrink is what makes the build work at all.
func TestResolveShrinkers(t *testing.T) {
	yes := true
	no := false

	cases := []struct {
		name       string
		cfg        *config.Config
		pg, r8     bool
		keepKotlin bool
		wantR8     bool
		wantPG     bool
		wantInfo   string
	}{
		{
			name:   "plain java project shrinks nothing",
			cfg:    &config.Config{},
			wantR8: false,
			wantPG: false,
		},
		{
			name:   "r8 flag runs r8",
			cfg:    &config.Config{},
			r8:     true,
			wantR8: true,
			wantPG: false,
		},
		{
			name:   "proguard flag runs proguard",
			cfg:    &config.Config{},
			pg:     true,
			wantR8: false,
			wantPG: true,
		},
		{
			name:   "yml R8 true runs r8",
			cfg:    &config.Config{R8: true},
			wantR8: true,
			wantPG: false,
		},
		{
			name:   "yml proguard true runs proguard",
			cfg:    &config.Config{Proguard: &yes},
			wantR8: false,
			wantPG: true,
		},
		{
			name:       "kotlin project forces r8 even with R8 false in yml",
			cfg:        &config.Config{R8: false},
			keepKotlin: true,
			wantR8:     true,
			wantPG:     false,
			wantInfo:   "Shrinking with R8 — the Kotlin standard library",
		},
		{
			name:       "kotlin project with proguard keeps proguard, no forced r8",
			cfg:        &config.Config{Proguard: &yes},
			keepKotlin: true,
			wantR8:     false,
			wantPG:     true,
		},
		{
			name:       "kotlin project with r8 flag runs r8 without the forced note",
			cfg:        &config.Config{},
			r8:         true,
			keepKotlin: true,
			wantR8:     true,
			wantPG:     false,
		},
		{
			name:     "xtend project forces r8",
			cfg:      &config.Config{Xtend: true},
			wantR8:   true,
			wantPG:   false,
			wantInfo: "Shrinking with R8 — the Xtend runtime libraries",
		},
		{
			name:   "xtend project with proguard keeps proguard",
			cfg:    &config.Config{Xtend: true, Proguard: &yes},
			wantR8: false,
			wantPG: true,
		},
		{
			name:       "kotlin project with proguard false in yml still forces r8",
			cfg:        &config.Config{Proguard: &no},
			keepKotlin: true,
			wantR8:     true,
			wantPG:     false,
			wantInfo:   "Shrinking with R8 — the Kotlin standard library",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var infos []string
			gotR8, gotPG := resolveShrinkers(tc.cfg, tc.pg, tc.r8, tc.keepKotlin, func(msg string) { infos = append(infos, msg) })
			if gotR8 != tc.wantR8 || gotPG != tc.wantPG {
				t.Fatalf("resolveShrinkers() = r8=%v pg=%v, want r8=%v pg=%v", gotR8, gotPG, tc.wantR8, tc.wantPG)
			}
			if tc.wantInfo == "" {
				if len(infos) != 0 {
					t.Fatalf("unexpected info messages: %v", infos)
				}
				return
			}
			if len(infos) != 1 || !strings.Contains(infos[0], tc.wantInfo) {
				t.Fatalf("info = %v, want one message containing %q", infos, tc.wantInfo)
			}
		})
	}
}
