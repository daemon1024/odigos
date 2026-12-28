package python

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/odigos-io/odigos/procdiscovery/pkg/process"
)

// containerRoot creates files under a temporary directory and opens it as a container's root.
// A path that ends with a slash is a directory.
func containerRoot(t *testing.T, files map[string]string) *os.Root {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		file := filepath.Join(dir, name)
		parent := filepath.Dir(file)
		if strings.HasSuffix(name, "/") {
			parent = file
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(name, "/") {
			continue
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestInstalledLibraries(t *testing.T) {
	root := containerRoot(t, map[string]string{
		"first/PyYAML-6.0.2.dist-info/":                               "",
		"first/typing_extensions-4.12.2.dist-info/":                   "",
		"first/ruamel.yaml.clib-0.2.8.dist-info/":                     "",
		"first/torch-2.4.0+cu121.dist-info/":                          "",
		"first/Django-5.2rc1.dist-info/":                              "",
		"first/zope.interface-5.4.0-py3.9-linux-x86_64.egg-info/":     "",
		"first/requests-2.28.1.egg-info":                              "",
		"first/itsdangerous-1.1.0-py3.8.egg/":                         "",
		"first/yaml/":                                                 "",
		"first/six.py":                                                "",
		"first/~umpy-1.26.4.dist-info/":                               "",
		"first/unversioned.egg-info/":                                 "",
		"second/pyyaml-5.3.1.dist-info/":                              "",
		"second/idna-3.7.dist-info/":                                  "",
		"file-not-a-directory":                                        "",
		"elsewhere/not_on_the_path-1.0.dist-info/":                    "",
		"first/python_dash-in-name-1.0.dist-info/direct_url.json":     "",
		"first/backports.functools_lru_cache-1.6.1.dist-info/RECORD":  "",
		"second/backports_functools_lru_cache-1.5.0.dist-info/RECORD": "",
	})
	expected := map[string]string{
		"pyyaml":                        "6.0.2",
		"typing-extensions":             "4.12.2",
		"ruamel-yaml-clib":              "0.2.8",
		"torch":                         "2.4.0+cu121",
		"django":                        "5.2rc1",
		"zope-interface":                "5.4.0",
		"requests":                      "2.28.1",
		"itsdangerous":                  "1.1.0",
		"idna":                          "3.7",
		"python-dash-in-name":           "1.0",
		"backports-functools-lru-cache": "1.6.1",
	}
	result := installedLibraries(root, []string{"/first", "/missing", "/file-not-a-directory", "/second"})
	if !maps.Equal(result, expected) {
		t.Errorf("installedLibraries() = %v; want %v", result, expected)
	}
}

func TestSymlinksResolveInTheContainer(t *testing.T) {
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "secret-1.0.dist-info"), 0o755); err != nil {
		t.Fatal(err)
	}
	root := containerRoot(t, map[string]string{
		"app/":              "",
		"opt/v1/bin/python": "",
		"opt/v1/pyvenv.cfg": "home = /usr/local/bin\n",
		"opt/v1/lib/python3.12/site-packages/idna-3.7.dist-info/": "",
	})
	for link, target := range map[string]string{
		"app/.venv":    "/opt/current",
		"opt/current":  "v1",
		"opt/v1/lib64": "lib",
		"app/outside":  outside,
		"app/above":    "../../../../../.." + outside,
		"app/loop":     "/app/loop",
	} {
		if err := os.Symlink(target, filepath.Join(root.Name(), link)); err != nil {
			t.Fatal(err)
		}
	}

	if prefix, _ := findVenv(root, "/app/.venv/bin/python"); prefix != "/app/.venv" {
		t.Errorf("findVenv() = %q; want /app/.venv", prefix)
	}
	expected := map[string]string{"idna": "3.7"}
	for _, lib := range []string{"lib", "lib64"} {
		if result := installedLibraries(root, []string{"/app/.venv/" + lib + "/python3.12/site-packages"}); !maps.Equal(result, expected) {
			t.Errorf("installedLibraries() in %s = %v; want %v", lib, result, expected)
		}
	}
	if result := installedLibraries(root, []string{"/app/outside", "/app/above", "/app/loop"}); len(result) != 0 {
		t.Errorf("installedLibraries() = %v; want nothing from outside of the root", result)
	}
}

func TestNamedPipesDoNotBlock(t *testing.T) {
	root := containerRoot(t, map[string]string{"venv/bin/python": ""})
	for _, name := range []string{"deps", "venv/pyvenv.cfg"} {
		if err := syscall.Mkfifo(filepath.Join(root.Name(), name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if result := installedLibraries(root, []string{"/deps"}); len(result) != 0 {
		t.Errorf("installedLibraries() = %v; want none", result)
	}
	if prefix, _ := findVenv(root, "/venv/bin/python"); prefix != "" {
		t.Errorf("findVenv() = %q; want none", prefix)
	}
}

func TestLibraryDirs(t *testing.T) {
	const venvConfig = "home = /usr/local/bin\ninclude-system-site-packages = false\nversion = 3.12.4\n"

	tests := []struct {
		name     string
		files    map[string]string
		exePath  string
		cmdLine  string
		envs     map[string]string
		maps     string
		expected []string
	}{
		{
			name:    "official image, with libraries of the user",
			files:   map[string]string{"usr/local/bin/python": ""},
			exePath: "/usr/local/bin/python3.12",
			cmdLine: "python\x00app.py\x00",
			envs:    map[string]string{"PATH": "/usr/local/bin:/usr/bin", "HOME": "/root"},
			expected: []string{
				"/root/.local/lib/python3.12/site-packages",
				"/root/.local/lib64/python3.12/site-packages",
				"/usr/local/lib/python3.12/site-packages",
				"/usr/local/lib64/python3.12/site-packages",
			},
		},
		{
			name:    "virtual environment on the PATH",
			files:   map[string]string{"app/.venv/bin/python": "", "app/.venv/pyvenv.cfg": venvConfig, "usr/local/bin/python": ""},
			exePath: "/usr/local/bin/python3.12",
			cmdLine: "python\x00app.py\x00",
			envs:    map[string]string{"PATH": "/app/.venv/bin:/usr/local/bin", "HOME": "/root"},
			expected: []string{
				"/app/.venv/lib/python3.12/site-packages",
				"/app/.venv/lib64/python3.12/site-packages",
			},
		},
		{
			name:    "virtual environment by a path relative to the working directory",
			files:   map[string]string{"work/venv/bin/python": "", "work/venv/pyvenv.cfg": venvConfig},
			exePath: "/usr/local/bin/python3.12",
			cmdLine: "venv/bin/python\x00app.py\x00",
			expected: []string{
				"/work/venv/lib/python3.12/site-packages",
				"/work/venv/lib64/python3.12/site-packages",
			},
		},
		{
			name:    "virtual environment with a copy of the interpreter and the system's libraries",
			files:   map[string]string{"venv/bin/python": "", "venv/pyvenv.cfg": "home = /opt/py/bin\ninclude-system-site-packages = true\nversion_info = 3.11.2.final.0\n"},
			exePath: "/venv/bin/python",
			cmdLine: "/venv/bin/python\x00-m\x00app\x00",
			expected: []string{
				"/venv/lib/python3.11/site-packages",
				"/venv/lib64/python3.11/site-packages",
				"/opt/py/lib/python3.11/site-packages",
				"/opt/py/lib64/python3.11/site-packages",
			},
		},
		{
			name:    "overwritten command line and environment",
			exePath: "/usr/local/bin/python3.12",
			cmdLine: "gunicorn: master [app:app]\x00",
			maps: "aaaab0-aaaab1 r-xp 00000000 00:2f 1 /usr/local/bin/python3.12\n" +
				"ffff80-ffff81 r-xp 00000000 00:2f 2 /app/.venv/lib/python3.12/site-packages/setproctitle/_setproctitle.so\n" +
				"ffff90-ffff91 rw-p 00000000 00:00 0 [stack]\n",
			expected: []string{
				"/app/.venv/lib/python3.12/site-packages",
				"/usr/local/lib/python3.12/site-packages",
				"/usr/local/lib64/python3.12/site-packages",
			},
		},
		{
			name:    "PYTHONPATH without the libraries of the odigos agent",
			exePath: "/usr/local/bin/python3.12",
			envs:    map[string]string{"PYTHONPATH": "/deps/:relative::/var/odigos/python:/var/odigos"},
			maps:    "ffff80-ffff81 r-xp 00000000 00:2f 2 /var/odigos/python/lib/site-packages/wrapt/_wrappers.so\n",
			expected: []string{
				"/deps",
				"/usr/local/lib/python3.12/site-packages",
				"/usr/local/lib64/python3.12/site-packages",
			},
		},
		{
			name:    "Python of the operating system",
			exePath: "/usr/bin/python3.11",
			expected: []string{
				"/usr/local/lib/python3.11/dist-packages",
				"/usr/lib/python3/dist-packages",
				"/usr/lib/python3.11/dist-packages",
				"/usr/local/lib64/python3.11/site-packages",
				"/usr/local/lib/python3.11/site-packages",
				"/usr/lib64/python3.11/site-packages",
				"/usr/lib/python3.11/site-packages",
			},
		},
		{
			name:    "embedded interpreter",
			exePath: "/usr/local/bin/uwsgi",
			maps:    "ffff80-ffff81 r-xp 00000000 00:2f 2 /usr/local/lib/libpython3.10.so.1.0\n",
			expected: []string{
				"/usr/local/lib/python3.10/site-packages",
				"/usr/local/lib64/python3.10/site-packages",
			},
		},
		{
			name:    "unknown version",
			exePath: "/usr/local/bin/python",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pcx := process.NewProcessContext(process.Details{
				ExePath:      tt.exePath,
				CmdLine:      tt.cmdLine,
				Environments: process.ProcessEnvs{DetailedEnvs: tt.envs},
			})
			result := libraryDirs(containerRoot(t, tt.files), pcx, "/work", strings.NewReader(tt.maps))
			if !slices.Equal(result, tt.expected) {
				t.Errorf("libraryDirs() = %q; want %q", result, tt.expected)
			}
		})
	}
}
