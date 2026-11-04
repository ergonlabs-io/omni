package docs

// WithEngine makes a Client run engine in place of the staged Node, for tests.
func WithEngine(o Options, engine func(staged, call string) ([]string, []string)) Options {
	o.engine = engine
	return o
}

var CheckPackage = checkPackage

// Engine runs the engine script itself, for tests of what it does with no
// worker around it.
var EngineScript = engineScript
