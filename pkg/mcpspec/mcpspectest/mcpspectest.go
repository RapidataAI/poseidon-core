// Package mcpspectest holds user-pack MCP server files for tests.
package mcpspectest

import "embed"

//go:embed user/*.yaml
var user embed.FS

// User is the user-pack file user/<id>.yaml; it panics on an id with no file.
func User(id string) []byte {
	b, err := user.ReadFile("user/" + id + ".yaml")
	if err != nil {
		panic(err)
	}
	return b
}
