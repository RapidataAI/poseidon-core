# Vessel images for PR checks and local compose: `docker buildx bake -f docker-bake.hcl core-composite --load`,
# the public shape: examples/org/image (poseidon-os plus claude) under the platform.
# push_main builds the same Dockerfiles one by one with OS_IMAGE set to the pushed tag.
# A registry holding <image>:buildcache layers to start from; empty builds cold.
variable "CACHE" {
  default = ""
}

target "os" {
  context    = "."
  dockerfile = "images/os/Dockerfile"
  cache-from = CACHE == "" ? [] : ["type=registry,ref=${CACHE}/poseidon-os:buildcache"]
}

target "platform" {
  context    = "."
  dockerfile = "images/platform/Dockerfile"
  args       = { OS_IMAGE = "poseidon-os" }
  contexts   = { poseidon-os = "target:os" }
  cache-from = CACHE == "" ? [] : ["type=registry,ref=${CACHE}/poseidon-platform:buildcache"]
  tags       = ["poseidon-platform:ci"]
}

target "org-example" {
  context  = "examples/org/image"
  args     = { OS_IMAGE = "poseidon-os" }
  contexts = { poseidon-os = "target:os" }
}

target "core-composite" {
  context    = "images"
  dockerfile = "composite.Dockerfile"
  contexts   = { org = "target:org-example", platform = "target:platform", module-browser = "target:module-browser", module-claude = "target:module-claude", module-openrouter = "target:module-openrouter" }
  tags       = ["poseidon-core-composite:ci"]
}

target "module-fixture" {
  context = "hack/module-fixture"
  tags    = ["poseidon-module-fixture:ci"]
}

target "module-browser" {
  context    = "."
  dockerfile = "gateway/modules/browser/image/Dockerfile"
  args       = { OS_IMAGE = "poseidon-os" }
  contexts   = { poseidon-os = "target:os" }
  tags       = ["poseidon-module-browser:ci"]
}

target "module-claude" {
  context    = "."
  dockerfile = "gateway/modules/claude/image/Dockerfile"
  tags       = ["poseidon-module-claude:ci"]
}

target "module-openrouter" {
  context    = "."
  dockerfile = "gateway/modules/openrouter/image/Dockerfile"
  args       = { OS_IMAGE = "poseidon-os" }
  contexts   = { poseidon-os = "target:os" }
  tags       = ["poseidon-module-openrouter:ci"]
}
