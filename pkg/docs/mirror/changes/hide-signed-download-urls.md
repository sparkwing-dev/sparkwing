### Security

- **cli:** A failed release download no longer prints the signed part of a redirect URL
  When a redirect to the release file failed or was refused, `sparkwing update`
  and engine downloads printed the whole address. Its query can hold a signature
  that lets others fetch the file until it expires. The error now shows the
  address without its query or password.
