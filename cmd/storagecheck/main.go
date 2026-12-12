// Command storagecheck reports database access that goes around the storage
// facade (ADR-0021). The same analyzer runs in go test ./...; this command
// runs it standalone, for example as go vet -vettool.
package main

import (
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/OpenPhase-Labs-Org/tsigma/internal/storage/storagecheck"
)

func main() {
	singlechecker.Main(storagecheck.Analyzer)
}
