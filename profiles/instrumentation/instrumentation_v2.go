package instrumentation

import (
	"github.com/odigos-io/odigos/common"
	"github.com/odigos-io/odigos/profiles/profile"
)

// InstrumentationV2Profile uses the v2 instrumentation of every language that has one. The Helm value
// instrumentationVersion=v2 adds each language's profile instead, so instrumentationVersionOverrides can
// keep a language on v1.
var InstrumentationV2Profile = profile.Profile{
	ProfileName:      common.ProfileName("instrumentation-v2"),
	ShortDescription: "Use instrumentation version v2 for every language that has one (Helm: instrumentationVersion=v2)",
	Dependencies: []common.ProfileName{
		InstrumentationV2PythonProfile.ProfileName,
		InstrumentationV2JavaProfile.ProfileName,
		InstrumentationV2NodejsProfile.ProfileName,
	},
}

// InstrumentationV2PythonProfile uses python-ebpf for Python workloads.
var InstrumentationV2PythonProfile = profile.Profile{
	ProfileName:      common.ProfileName("instrumentation-v2-python"),
	ShortDescription: "Use instrumentation version v2 for Python: python-ebpf (Helm: instrumentationVersion=v2)",
}

// InstrumentationV2JavaProfile uses java-ebpf for Java workloads.
var InstrumentationV2JavaProfile = profile.Profile{
	ProfileName:      common.ProfileName("instrumentation-v2-java"),
	ShortDescription: "Use instrumentation version v2 for Java: java-ebpf, beta (Helm: instrumentationVersion=v2)",
}

// InstrumentationV2NodejsProfile uses nodejs-ebpf for Node.js workloads.
var InstrumentationV2NodejsProfile = profile.Profile{
	ProfileName:      common.ProfileName("instrumentation-v2-nodejs"),
	ShortDescription: "Use instrumentation version v2 for Node.js: nodejs-ebpf, beta (Helm: instrumentationVersion=v2)",
}
