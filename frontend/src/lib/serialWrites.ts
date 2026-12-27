interface Lane<S> {
  tail: Promise<unknown>
  size: number
  state: S
}

// SerialWrites sends the writes that share a key one at a time, in the order they were made, and
// folds what each settles with into state the last one to settle reconciles the cache from.
export class SerialWrites<S> {
  private lanes = new Map<string, Lane<S>>()
  private readonly initialState: () => S

  constructor(initialState: () => S) {
    this.initialState = initialState
  }

  private lane(key: string): Lane<S> {
    let lane = this.lanes.get(key)
    if (!lane) {
      lane = { tail: Promise.resolve(), size: 0, state: this.initialState() }
      this.lanes.set(key, lane)
    }
    return lane
  }

  // reserve counts a write before its enqueue, so an async onMutate can't see its lane drained and closed;
  // that write's enqueue then passes reserved.
  reserve(key: string): S {
    const lane = this.lane(key)
    lane.size++
    return lane.state
  }

  // busy is key's state while a write under key is outstanding, without opening a lane.
  busy(key: string): S | undefined {
    return this.lanes.get(key)?.state
  }

  // enqueue starts write once every earlier write under key has settled; call it from a mutationFn.
  enqueue<T>(key: string, write: () => Promise<T>, reserved = false): Promise<T> {
    const lane = this.lane(key)
    if (!reserved) lane.size++
    const result = lane.tail.then(write)
    lane.tail = result.catch(() => undefined)
    return result
  }

  // settle folds one settled write into key's state; it returns that state once no write under key is left.
  settle(key: string, fold: (state: S) => S): S | undefined {
    const lane = this.lanes.get(key)
    if (!lane) return undefined
    lane.state = fold(lane.state)
    if (--lane.size > 0) return undefined
    this.lanes.delete(key)
    return lane.state
  }
}
