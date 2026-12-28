### Fixed

- **logs:** A burst of output that is slow to store no longer has lines cut into two records
  A 25 ms idle flush left over from an earlier chunk could run while output was still arriving and cut a line in half, so `runs grep` could not match it. A line can still appear in parts if the host receives no more of it within 25 ms of storing the last chunk, which can happen when the process pauses mid-line or on a heavily loaded machine.
