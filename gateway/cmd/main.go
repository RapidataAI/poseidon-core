// Command poseidon-gateway is the gateway with every module this repo compiles in.
package main

import (
	"os"

	"github.com/RapidataAI/poseidon-core/gateway/modules/all"
	"github.com/RapidataAI/poseidon-core/gateway/server"
)

func main() { os.Exit(server.Main(server.Options{Modules: all.Compiled()})) }
