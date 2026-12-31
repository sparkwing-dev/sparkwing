### Security

- **controller:** A credential is refused when any credential above it belongs to another team
  The controller compared only the presented credential with the team before it
  released a Git credential or did other team work. It now checks every parent
  as well. Sparkwing never issues such a credential, so this matters only if
  stored credential records were altered. Cloud jobs work as before.
