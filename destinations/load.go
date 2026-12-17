package destinations

import (
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/odigos-io/odigos/common/config"
)

//go:embed data/*
var destsFS embed.FS

// array of all destinations configs
var loadedDestinations []Destination

// map from destination type to destination config object
var destinationsByType map[string]Destination

// loadOnce parses the embedded catalog the first time Load is called. It never changes at
// runtime, and callers such as the VM agent's collector config generator call Load on every
// regeneration.
var loadOnce = sync.OnceValue(func() error { return load(destsFS) })

func Load() error {
	return loadOnce()
}

func Get() []Destination {
	return loadedDestinations
}

func GetDestinationByType(destType string) (Destination, bool) {
	dest, ok := destinationsByType[destType]
	return dest, ok
}

// checkExporterSettings rejects a setting name the catalog entry lists that doesn't exist.
func checkExporterSettings(dest Destination) error {
	for _, name := range dest.Spec.ExporterSettings {
		if !slices.Contains(config.ExporterSettingNames, name) {
			return fmt.Errorf("destination %s: unknown exporter setting %q (known: %v)",
				dest.Metadata.Type, name, config.ExporterSettingNames)
		}
	}
	return nil
}

func load(fsys fs.FS) error {
	var dests []Destination
	var destsByTypeMap = make(map[string]Destination)

	// load all files in the data directory
	files, err := fs.ReadDir(fsys, "data")
	if err != nil {
		return err
	}

	for _, file := range files {
		fileName := file.Name()

		// check if fileName ends with .yaml or .yml
		if !strings.HasSuffix(fileName, ".yaml") && !strings.HasSuffix(fileName, ".yml") {
			continue
		}

		// load each file
		bytesData, err := fs.ReadFile(fsys, "data/"+file.Name())
		if err != nil {
			return err
		}

		var dest Destination
		err = yaml.Unmarshal(bytesData, &dest)
		if err != nil {
			return err
		}

		if err := checkExporterSettings(dest); err != nil {
			return err
		}

		destsByTypeMap[string(dest.Metadata.Type)] = dest
		dests = append(dests, dest)
	}

	destinationsByType = destsByTypeMap
	loadedDestinations = dests
	return nil
}
