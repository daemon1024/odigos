package golang

import (
	"maps"
	"runtime/debug"
	"testing"
)

func TestLibrariesFromBuildInfo(t *testing.T) {
	tests := []struct {
		name      string
		buildInfo *debug.BuildInfo
		expected  map[string]string
	}{
		{
			name: "modules and runtime",
			buildInfo: &debug.BuildInfo{
				GoVersion: "go1.24.3",
				Main:      debug.Module{Path: "example.com/app", Version: "(devel)"},
				Deps: []*debug.Module{
					{Path: "github.com/gin-gonic/gin", Version: "v1.10.0"},
					{Path: "github.com/sirupsen/logrus", Version: "v1.9.0", Replace: &debug.Module{Path: "github.com/sirupsen/logrus", Version: "v1.9.3"}},
					{Path: "github.com/jackc/pgx/v5", Version: "v5.7.1", Replace: &debug.Module{Path: "github.com/acme/pgx/v5", Version: "v5.7.1-acme.1"}},
					{Path: "example.com/local", Version: "v0.1.0", Replace: &debug.Module{Path: "../local"}},
				},
			},
			expected: map[string]string{
				"github.com/gin-gonic/gin":   "v1.10.0",
				"github.com/sirupsen/logrus": "v1.9.3",
				"github.com/jackc/pgx/v5":    "v5.7.1",
				"example.com/local":          "v0.1.0",
				"std":                        "1.24.3",
			},
		},
		{
			name: "unknown go version",
			buildInfo: &debug.BuildInfo{
				GoVersion: "devel",
				Deps:      []*debug.Module{{Path: "github.com/gin-gonic/gin", Version: "v1.10.0"}},
			},
			expected: map[string]string{"github.com/gin-gonic/gin": "v1.10.0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := librariesFromBuildInfo(tt.buildInfo)
			if !maps.Equal(result, tt.expected) {
				t.Errorf("librariesFromBuildInfo() = %v; want %v", result, tt.expected)
			}
		})
	}
}
