### Fixed

- **runs:** Keep a run's owner lease while the controller answers slowly
  Under heavy load a run could fail with `agent_lost` ("owner execution lost") although its controller still
  answered: each owner renewal first re-read its own authentication from the controller, a renewal that hung
  waited until the whole three-minute lease ran out, and a failed renewal waited a full minute before trying
  again. An owner now renews with the authority it was awarded, which the controller still checks on every
  renewal, each renewal attempt gives up after a quarter of the lease, and a failed attempt is retried within
  seconds, so several attempts fit inside the lease. The lease length is unchanged.
