// eslint-disable-next-line @typescript-eslint/triple-slash-reference -- a deployment's tsc includes only its own sources
/// <reference path="./virtual.d.ts" />
import { modules } from 'virtual:poseidon/modules'
import { installModules } from './registry'

// The one file that loads the modules Vite's poseidonModules compiled in; the app and every story import it
// first. Core reaches a module only through the registry it fills.
installModules(modules)
