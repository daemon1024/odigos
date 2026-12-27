package instrumentationrules

import "github.com/odigos-io/odigos/common"

type InstrumentationLibrary struct {

	// the programming language of the relevant library
	Language common.ProgrammingLanguage `json:"Language" yaml:"Language"`

	// the name of the library to configure. required.
	// exact syntax and format depends on the programming language.
	LibraryName string `json:"libraryName" yaml:"libraryName"`
}

// +kubebuilder:object:generate=true
// +kubebuilder:deepcopy-gen=true

type TraceVerbosity struct {

	// instrumentation libraries to configure
	// the library name shouold be the same as the "instrumentation scope name" that can be found on the generate span attributes.
	DisabledLibraries []InstrumentationLibrary `json:"disabledLibraries,omitempty" yaml:"disabledLibraries,omitempty"`

	// for instrumentation libraries that are disabled by default, this field can be used to enable them.
	// the list of such libraries is small and depends on the language and agent type.
	// common example: nodejs fs, dns, net instrumentations are disabled by default and can be opt-in for trace collection.
	EnabledLibraries []InstrumentationLibrary `json:"enabledLibraries,omitempty" yaml:"enabledLibraries,omitempty"`

	// configures the spans recorded for DNS lookups (resolving a host name to addresses),
	// for any language and whichever library makes the lookup, so the library names need not be known.
	Dns *DnsTraceVerbosity `json:"dns,omitempty" yaml:"dns,omitempty"`

	// configures the spans recorded for TLS handshakes (negotiating an encrypted connection),
	// for any language and whichever library makes the connection, so the library names need not be known.
	Tls *TlsTraceVerbosity `json:"tls,omitempty" yaml:"tls,omitempty"`
}

// +kubebuilder:object:generate=true
// +kubebuilder:deepcopy-gen=true

type DnsTraceVerbosity struct {

	// true records a span for each DNS lookup, false drops them.
	// when unset, the agent default for the language applies (for example, nodejs records no dns spans by default).
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}

// +kubebuilder:object:generate=true
// +kubebuilder:deepcopy-gen=true

type TlsTraceVerbosity struct {

	// true records a span for each TLS handshake, false drops them.
	// when unset, the agent default for the language applies (for example, java records no tls spans by default).
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty"`
}
