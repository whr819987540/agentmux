/**
 * R4F-16 / R4F-20: orders the answers of one list endpoint. They can overtake each other, and a
 * change made in this window: an answer requested before the change may have been built without
 * it. Such an answer is not applied but asked for again, since it may hold other news too. The
 * session tree follows the same rule (AppStore.changeInactiveTrees, R4F-15).
 */
export class ListLoads {
  private issued = 0;
  private applied = 0;
  /** Requests up to this one were sent before the last change made here. */
  private outdated = 0;

  /** A request goes out; the number names it in `judge`. */
  start(): number {
    this.issued += 1;
    return this.issued;
  }

  /** A change made in this window was applied to the list. */
  changed(): void {
    this.outdated = this.issued;
  }

  /** What to do with an answer: `drop` means a newer one was applied or is on its way. */
  judge(load: number): 'apply' | 'drop' | 'retry' {
    if (load <= this.outdated) return this.issued > this.outdated ? 'drop' : 'retry';
    if (load < this.applied) return 'drop';
    this.applied = load;
    return 'apply';
  }
}
