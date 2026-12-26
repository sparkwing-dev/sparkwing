### Changed

- **admission:** CPU used by other programs is drawn from the reserve before it reduces what is granted
  Admission used to subtract other programs' CPU in addition to the 20%
  reserve, so a lightly used machine kept the whole reserve idle beside them
  and one-core jobs waited on a fraction of a core. Grantable CPU is now the
  machine less the larger of the reserve and other programs' CPU: a 10-core
  machine with 0.7 cores of other load grants 8 cores instead of 7.3, and with
  3 cores of other load it grants 7 instead of 5. Sparkwing work and other
  programs together can now fill the machine, so other programs have no idle
  CPU held back for them once they use the reserve. `admission.budget` caps
  what Sparkwing grants and keeps the rest free while other programs use
  less than that remainder. Memory is unchanged. See
  [external load](docs/admission.md#external-load).
