import type { PoseidonModule } from './types'
import claude from './claude'
import openrouter from './openrouter'
import dump from './dump'
import transcripts from './transcripts'
import memory from './memory'
import splits from './splits'
import mcp from './mcp'
import writeRuns from './write-runs'
import github from './github'

// The modules every Poseidon deployment can run, as `@poseidon/dashboard/modules/core` for poseidonModules.
const core: PoseidonModule[] = [claude, openrouter, dump, transcripts, memory, splits, mcp, github, writeRuns]
export default core
