### Changed

- **controller:** Attached local runs wait for status changes between completion checks
  A current CLI and local controller use a held request instead of polling run
  status every 200 ms. A current CLI still polls older controllers.
