### Security

- **cli:** Engine and version index downloads have a size limit
  A download was read whole into memory, whatever its size, before its signature
  was checked. The index, checksums and signatures may now be 1 MiB, and an
  executable 512 MiB. A longer one is refused.
