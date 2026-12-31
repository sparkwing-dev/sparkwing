### Fixed

- **controller:** A download or log stream that crosses midnight UTC counts toward both days
  The controller stored all of its bytes under the day it ended. After a restart
  the daily egress alarm could then start from a total that was too high.
