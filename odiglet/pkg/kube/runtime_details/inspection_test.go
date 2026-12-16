//go:build linux

package runtime_details

import (
	"testing"

	odigosv1 "github.com/odigos-io/odigos/api/odigos/v1alpha1"
	"github.com/odigos-io/odigos/common"
	"github.com/stretchr/testify/assert"
)

func newInspectionResults() InspectionResults {
	return InspectionResults{
		containerDetectedLanguages: make(map[string][]common.ProgramLanguageDetails),
	}
}

func TestCollectDetectedLanguages_SeparateContainers_NoConflict(t *testing.T) {
	t.Parallel()

	// Arrange: two containers, each with a single (different) language — no conflict
	results := newInspectionResults()

	containerALangs := map[int]common.ProgramLanguageDetails{
		100: {Language: common.JavaProgrammingLanguage, RuntimeVersion: "17.0.1"},
	}
	containerBLangs := map[int]common.ProgramLanguageDetails{
		200: {Language: common.PythonProgrammingLanguage, RuntimeVersion: "3.11.0"},
	}

	// Act
	collectDetectedLanguages("container-a", containerALangs, &results)
	collectDetectedLanguages("container-b", containerBLangs, &results)

	// Assert: no multi-language conflict — each container has exactly one language
	assert.Len(t, results.containerDetectedLanguages, 2)
	assert.Len(t, results.containerDetectedLanguages["container-a"], 1)
	assert.Equal(t, common.JavaProgrammingLanguage, results.containerDetectedLanguages["container-a"][0].Language)
	assert.Len(t, results.containerDetectedLanguages["container-b"], 1)
	assert.Equal(t, common.PythonProgrammingLanguage, results.containerDetectedLanguages["container-b"][0].Language)
}

func TestCollectDetectedLanguages_TwoContainersWithConflicts(t *testing.T) {
	t.Parallel()

	// Arrange: two containers, each with a multi-language conflict
	results := newInspectionResults()

	containerALangs := map[int]common.ProgramLanguageDetails{
		100: {Language: common.JavaProgrammingLanguage, RuntimeVersion: "17.0.1"},
		101: {Language: common.PythonProgrammingLanguage, RuntimeVersion: "3.11.0"},
	}
	containerBLangs := map[int]common.ProgramLanguageDetails{
		200: {Language: common.JavascriptProgrammingLanguage, RuntimeVersion: "18.0.0"},
		201: {Language: common.PythonProgrammingLanguage, RuntimeVersion: "3.11.0"},
	}

	// Act
	collectDetectedLanguages("container-a", containerALangs, &results)
	collectDetectedLanguages("container-b", containerBLangs, &results)

	// Assert: both containers have multi-language conflicts
	assert.Len(t, results.containerDetectedLanguages, 2)
	assert.Len(t, results.containerDetectedLanguages["container-a"], 2)
	assert.Len(t, results.containerDetectedLanguages["container-b"], 2)
}

func TestSortedDetectedLibraries(t *testing.T) {
	t.Parallel()

	assert.Nil(t, sortedDetectedLibraries(nil))
	assert.Equal(t, []odigosv1.DetectedLibrary{
		{Name: "github.com/gin-gonic/gin", Version: "v1.10.0"},
		{Name: "github.com/sirupsen/logrus"},
		{Name: "std", Version: "1.24.3"},
	}, sortedDetectedLibraries(map[string]string{
		"std":                        "1.24.3",
		"github.com/sirupsen/logrus": "",
		"github.com/gin-gonic/gin":   "v1.10.0",
	}))
}

func TestMergeRuntimeDetails_DetectedLibraries(t *testing.T) {
	t.Parallel()

	recorded := []odigosv1.DetectedLibrary{{Name: "github.com/gin-gonic/gin", Version: "v1.10.0"}, {Name: "std", Version: "1.24.3"}}
	upgraded := []odigosv1.DetectedLibrary{{Name: "github.com/gin-gonic/gin", Version: "v1.11.0"}, {Name: "std", Version: "1.24.3"}}

	tests := []struct {
		name            string
		newLibraries    []odigosv1.DetectedLibrary
		expectedUpdated bool
		expected        []odigosv1.DetectedLibrary
	}{
		{name: "same libraries", newLibraries: recorded, expectedUpdated: false, expected: recorded},
		{name: "new version of the application", newLibraries: upgraded, expectedUpdated: true, expected: upgraded},
		{name: "libraries not detected", newLibraries: nil, expectedUpdated: false, expected: recorded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			existing := odigosv1.RuntimeDetailsByContainer{ContainerName: "app", Language: common.GoProgrammingLanguage, DetectedLibraries: recorded}
			newDetails := odigosv1.RuntimeDetailsByContainer{ContainerName: "app", Language: common.GoProgrammingLanguage, DetectedLibraries: tt.newLibraries}

			updated := mergeRuntimeDetails(&existing, newDetails, "default/app")

			assert.Equal(t, tt.expectedUpdated, updated)
			assert.Equal(t, tt.expected, existing.DetectedLibraries)
		})
	}
}
