package architecture

// A2A inbound adapter fitness (docs/adr/0015-a2a-inbound-adapter.md; the fleet
// rule .claude/rules/fleet/a2a.md).
//
//   - TestA2AAdapterDependencyRule: the A2A adapter is additive, never
//     load-bearing for the OLTP composition root. It may depend only on the
//     application and domain layers (never on an outbound adapter, never on a
//     sibling inbound adapter, never on cmd), and nothing else in internal/ may
//     depend on it. The twin of TestMCPAdapterDependencyRule.
//   - TestNoOutboundA2AClient: A2A CLIENTS are rare and deliberate (the fleet
//     rule). This context only answers: no non-test file under the adapter or
//     cmd/a2a imports the SDK's client package. TestNoOutboundA2AClientSensorBites
//     proves the detector flags a plain, an aliased and a blank import and
//     passes the server packages, so the sensor cannot pass vacuously.

import (
	"fmt"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"

	archgo "github.com/arch-go/arch-go/api"
	"github.com/arch-go/arch-go/api/configuration"
)

func TestA2AAdapterDependencyRule(t *testing.T) {
	moduleInfo := configuration.Load(modulePath)

	t.Run("a2a adapter depends only on application and domain", func(t *testing.T) {
		assertArchGoPasses(t, archgo.CheckArchitecture(moduleInfo, configuration.Config{
			DependenciesRules: []*configuration.DependenciesRule{{
				Package: "**.internal.adapters.inbound.a2a.**",
				ShouldOnlyDependsOn: &configuration.Dependencies{
					Internal: []string{
						"**.internal.adapters.inbound.a2a.**",
						"**.internal.application.**",
						"**.internal.domain.**",
					},
				},
			}},
		}))
	})

	t.Run("nothing else depends on the a2a adapter", func(t *testing.T) {
		assertArchGoPasses(t, archgo.CheckArchitecture(moduleInfo, configuration.Config{
			DependenciesRules: []*configuration.DependenciesRule{{
				Package:            "**.internal.**",
				ShouldNotDependsOn: &configuration.Dependencies{Internal: []string{"**.internal.adapters.inbound.a2a.**"}},
			}},
		}))
	})
}

// a2aClientPath is the import path of the SDK's outbound client package.
const a2aClientPath = "a2a-go/v2/a2aclient"

// a2aClientImports parses src and returns one finding per import of the A2A
// client package ("file:line imports path").
func a2aClientImports(filename string, src any) ([]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		if strings.Contains(path, a2aClientPath) {
			out = append(out, fmt.Sprintf("%s imports %s", fset.Position(imp.Pos()), path))
		}
	}
	return out, nil
}

func TestNoOutboundA2AClient(t *testing.T) {
	var files []string
	for _, root := range []string{"../adapters/inbound/a2a", "../../cmd/a2a"} {
		files = append(files, goFilesUnder(t, root, false)...)
	}
	if len(files) == 0 {
		t.Fatal("no non-test Go file under the a2a adapter or cmd/a2a: the sensor is looking in the wrong place (vacuous pass refused)")
	}
	for _, path := range files {
		found, err := a2aClientImports(path, nil)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, finding := range found {
			t.Errorf("ARCHITECTURE VIOLATION (contents rule)\n  RULE:    this context only answers A2A; it has no outbound A2A client\n  WHAT:    %s\n"+
				"  WHY:     A2A clients are rare and deliberate (fleet rule a2a.md); delegation out of this context needs an ADR first.\n"+
				"  FIX:     remove the client; facts leave through the outbox as CloudEvents.", finding)
		}
	}
}

func TestNoOutboundA2AClientSensorBites(t *testing.T) {
	const head = "package a2a\n\nimport (\n"
	for name, tc := range map[string]struct {
		imports string
		want    int
	}{
		"plain import":   {"\t\"github.com/a2aproject/a2a-go/v2/a2aclient\"\n", 1},
		"aliased import": {"\tc \"github.com/a2aproject/a2a-go/v2/a2aclient\"\n", 1},
		"blank import":   {"\t_ \"github.com/a2aproject/a2a-go/v2/a2aclient\"\n", 1},
		"server package": {"\t\"github.com/a2aproject/a2a-go/v2/a2asrv\"\n\t\"github.com/a2aproject/a2a-go/v2/a2a\"\n", 0},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := a2aClientImports("fixture.go", head+tc.imports+")\n")
			if err != nil || len(got) != tc.want {
				t.Fatalf("findings = %v, %v; want %d", got, err, tc.want)
			}
		})
	}
}
