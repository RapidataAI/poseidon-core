// Command manager is core's operator, driving the harnesses core's modules ship.
package main

import (
	"os"

	"github.com/RapidataAI/poseidon-core/operator/all"
	"github.com/RapidataAI/poseidon-core/operator/run"
)

func main() { os.Exit(run.Main(all.Options())) }
