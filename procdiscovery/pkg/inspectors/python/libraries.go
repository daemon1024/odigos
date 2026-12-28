package python

import (
	"bufio"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/odigos-io/odigos/procdiscovery/pkg/process"
)

const (
	// the agents odiglet mounts into the container bring libraries of their own, which are not the application's.
	odigosAgentsDir = "/var/odigos"

	venvConfigMaxSize = 64 << 10
)

var (
	// distributionRegex matches the entry an installer leaves beside a library, which names it and its version:
	// "PyYAML-6.0.2.dist-info", "PyYAML-5.3.1-py3.8.egg-info" or "PyYAML-5.3.1-py3.8-linux-x86_64.egg".
	distributionRegex = regexp.MustCompile(`^([A-Za-z0-9](?:[A-Za-z0-9._-]*[A-Za-z0-9])?)-(\d[^-]*)(?:-py\d.*)?\.(?:dist-info|egg-info|egg)$`)

	nameSeparatorsRegex = regexp.MustCompile(`[-_.]+`)
	minorVersionRegex   = regexp.MustCompile(`python(3\.\d+)`)
)

// GetLibraries returns the distributions installed where the process imports from, and the Python runtime under "std".
// They are read from the file system, so a library that was not imported yet is listed too.
func (p *PythonInspector) GetLibraries(pcx *process.ProcessContext) map[string]string {
	// an os.Root, since the container controls its symlinks and they must not lead out of it.
	root, err := os.OpenRoot(process.ProcFilePath(pcx.ProcessID, "root"))
	if err != nil {
		return nil
	}
	defer root.Close() //nolint:errcheck // we can't do anything if it fails

	cwd, err := os.Readlink(process.ProcFilePath(pcx.ProcessID, "cwd"))
	if err != nil {
		cwd = "/"
	}
	var maps io.Reader = strings.NewReader("")
	if mapsFile, err := pcx.GetMapsFile(); err == nil {
		maps = mapsFile
	}

	libraries := installedLibraries(root, libraryDirs(root, pcx, cwd, maps))
	if version := p.GetRuntimeVersion(pcx); version != "" {
		libraries["std"] = version
	}
	return libraries
}

// installedLibraries maps the distributions installed in dirs to their versions.
// When a distribution is in several directories, Python imports it from the first.
func installedLibraries(root *os.Root, dirs []string) map[string]string {
	libraries := make(map[string]string)
	for _, dir := range dirs {
		for _, entry := range readDir(root, dir) {
			match := distributionRegex.FindStringSubmatch(entry)
			if match == nil {
				continue
			}
			name := normalizeName(match[1])
			if _, found := libraries[name]; !found {
				libraries[name] = match[2]
			}
		}
	}
	return libraries
}

// normalizeName returns the one spelling PyPI and the advisories have for a distribution, whose installers write
// it in several: "PyYAML" is "pyyaml", "typing_extensions" is "typing-extensions".
// https://packaging.python.org/en/latest/specifications/name-normalization/
func normalizeName(name string) string {
	return strings.ToLower(nameSeparatorsRegex.ReplaceAllString(name, "-"))
}

// libraryDirs returns the directories the process imports installed libraries from, in the order Python searches them.
// It follows how Python sets sys.path at startup. Directories the application adds to sys.path itself are found only
// when a native library was loaded from them.
func libraryDirs(root *os.Root, pcx *process.ProcessContext, cwd string, maps io.Reader) []string {
	var dirs []string
	add := func(candidates ...string) {
		for _, dir := range candidates {
			if !path.IsAbs(dir) {
				continue
			}
			dir = path.Clean(dir)
			if dir == odigosAgentsDir || strings.HasPrefix(dir, odigosAgentsDir+"/") || slices.Contains(dirs, dir) {
				continue
			}
			dirs = append(dirs, dir)
		}
	}

	pythonPath, _ := pcx.LookupEnv(process.PythonPathConst)
	add(strings.Split(pythonPath, ":")...)

	mappedDirs, version := inspectMaps(maps)
	add(mappedDirs...)
	if match := minorVersionRegex.FindStringSubmatch(path.Base(pcx.ExePath)); match != nil {
		version = match[1]
	}

	basePrefix := path.Dir(path.Dir(pcx.ExePath))
	venvPrefix, venv := findVenv(root, launcherPath(root, pcx, cwd))
	if venvPrefix != "" {
		if version == "" {
			version = venv.version
		}
		add(sitePackages(venvPrefix, version)...)
		if !venv.systemSitePackages {
			return dirs
		}
		basePrefix = path.Dir(venv.home)
	}

	if home, ok := pcx.LookupEnv(process.HomeConst); ok && home != "" {
		add(sitePackages(path.Join(home, ".local"), version)...)
	}
	add(sitePackages(basePrefix, version)...)
	return dirs
}

// inspectMaps returns the site-packages directories that native libraries in the process were loaded from, and the
// version of the libpython it uses, empty when Python is linked into the executable.
// It works for a process that overwrote its command line and environment, as gunicorn does with setproctitle.
func inspectMaps(maps io.Reader) (dirs []string, version string) {
	scanner := bufio.NewScanner(maps)
	for scanner.Scan() {
		_, file, found := strings.Cut(scanner.Text(), "/")
		if !found {
			continue
		}
		file = "/" + file
		for _, name := range []string{"/site-packages/", "/dist-packages/"} {
			if parent, _, ok := strings.Cut(file, name); ok {
				if dir := path.Join(parent, name); !slices.Contains(dirs, dir) {
					dirs = append(dirs, dir)
				}
			}
		}
		if base := path.Base(file); strings.HasPrefix(base, libPythonStr) {
			if match := minorVersionRegex.FindStringSubmatch(base); match != nil {
				version = match[1]
			}
		}
	}
	return dirs, version
}

// launcherPath returns the path the process was started by, with its symlinks: a virtual environment is found next to
// the symlink, while the executable of the process is the interpreter it points to.
func launcherPath(root *os.Root, pcx *process.ProcessContext, cwd string) string {
	arg0, _, _ := strings.Cut(pcx.CmdLine, "\x00")
	var candidates []string
	switch {
	case arg0 == "":
	case path.IsAbs(arg0):
		candidates = []string{arg0}
	case strings.Contains(arg0, "/"):
		candidates = []string{path.Join(cwd, arg0)}
	default:
		searchPath, _ := pcx.LookupEnv(process.PathConst)
		for _, dir := range strings.Split(searchPath, ":") {
			candidates = append(candidates, path.Join(dir, arg0))
		}
	}
	for _, candidate := range candidates {
		if !path.IsAbs(candidate) {
			continue
		}
		if info, err := root.Stat(resolveInRoot(root, candidate)); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return pcx.ExePath
}

type venvConfig struct {
	// home is the directory of the interpreter the environment was created with.
	home               string
	version            string
	systemSitePackages bool
}

// findVenv returns the virtual environment the launcher belongs to, or an empty prefix when it is in none.
// https://docs.python.org/3/library/site.html
func findVenv(root *os.Root, launcher string) (prefix string, config venvConfig) {
	launcherDir := path.Dir(launcher)
	for _, dir := range []string{launcherDir, path.Dir(launcherDir)} {
		if content, ok := readVenvConfig(root, path.Join(dir, "pyvenv.cfg")); ok {
			return path.Dir(launcherDir), parseVenvConfig(content)
		}
	}
	return "", venvConfig{}
}

func readVenvConfig(root *os.Root, file string) (string, bool) {
	f, err := open(root, file)
	if err != nil {
		return "", false
	}
	defer f.Close() //nolint:errcheck // we can't do anything if it fails
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	content, err := io.ReadAll(io.LimitReader(f, venvConfigMaxSize))
	if err != nil {
		return "", false
	}
	return string(content), true
}

func parseVenvConfig(content string) venvConfig {
	var config venvConfig
	for line := range strings.Lines(content) {
		key, value, _ := strings.Cut(line, "=")
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "home":
			config.home = value
		case "include-system-site-packages":
			config.systemSitePackages = strings.EqualFold(value, "true")
		case "version", "version_info":
			if match := minorVersionRegex.FindStringSubmatch("python" + value); match != nil {
				config.version = match[1]
			}
		}
	}
	return config
}

// sitePackages returns the directories in which the Python installation at prefix may have libraries.
func sitePackages(prefix, version string) []string {
	if version == "" {
		return nil
	}
	python := "python" + version
	if prefix != "/usr" {
		return []string{
			path.Join(prefix, "lib", python, "site-packages"),
			path.Join(prefix, "lib64", python, "site-packages"),
		}
	}
	// the distribution's own Python: Debian and Ubuntu use dist-packages, the others site-packages.
	return []string{
		path.Join("/usr/local/lib", python, "dist-packages"),
		"/usr/lib/python3/dist-packages",
		path.Join("/usr/lib", python, "dist-packages"),
		path.Join("/usr/local/lib64", python, "site-packages"),
		path.Join("/usr/local/lib", python, "site-packages"),
		path.Join("/usr/lib64", python, "site-packages"),
		path.Join("/usr/lib", python, "site-packages"),
	}
}

// readDir returns the sorted names of the entries in dir, none when it can't be read.
func readDir(root *os.Root, dir string) []string {
	f, err := open(root, dir)
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // we can't do anything if it fails
	// the names read before an error are returned with it.
	names, _ := f.Readdirnames(-1)
	slices.Sort(names)
	return names
}

// open opens a file or a directory of the container for reading.
// The container could have a named pipe there, whose open would block without O_NONBLOCK.
func open(root *os.Root, file string) (*os.File, error) {
	return root.OpenFile(resolveInRoot(root, file), os.O_RDONLY|syscall.O_NONBLOCK, 0)
}

// resolveInRoot converts an absolute path in the container to the relative path without symlinks that an os.Root takes.
// An os.Root refuses to follow an absolute symlink, which in the container leads to a path in the same root.
func resolveInRoot(root *os.Root, file string) string {
	const maxLinks = 40 // as the kernel
	resolved := "."
	names := strings.Split(file, "/")
	for links := 0; len(names) > 0; {
		// resolved starts with a slash for Join, so ".." stops at the root.
		next := "." + path.Join("/", resolved, names[0])
		names = names[1:]
		target, err := root.Readlink(next)
		if err != nil || links == maxLinks {
			resolved = next
			continue
		}
		links++
		if path.IsAbs(target) {
			resolved = "."
		}
		names = append(strings.Split(target, "/"), names...)
	}
	return resolved
}
