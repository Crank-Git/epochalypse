# 0015 — Pause an agent that has no clock evidence

Date: 2026-12-26

Status: accepted by the maintainer.

## Context

The reviewed contract sets the permanent unsafe-clock latch after each failed clock assessment.
A test of v0.1.0 on three Linux hosts shows that this rule can defeat recovery.
On one host, chrony rejects noisy samples from a source that answers each poll.
The last good sample reaches an age of 323 seconds. The limit for its polling interval is 256 seconds.
The clock error is 1.3 milliseconds, and the error bound of chrony is approximately 26 milliseconds.
Two agents on that host set the latch and stop permanently.
Each of their switches already has one unavailable agent, so neither switch can release its content.

## Decision

Missing or old evidence pauses an agent. Only a wrong clock stops it permanently.

A pause supplies no sample. The agent then accepts no check-in, releases no share, and changes no durable state.
It checks again after each sampling interval and continues with the first good reading.
These conditions cause a pause:

- A failed, slow, or invalid acquisition.
- An unsynchronized daemon, an unreachable source, or an error above a limit.
- A suspend, a new boot, or a small clock step.

A fault sets the permanent latch. Each of these contradictions of the previous good reading is a fault:

- The wall clock moves more than two seconds away from the elapsed boot time.
- The measured offset of the wall clock is more than two seconds.

Without a previous good reading, the same deviation causes a pause. It can be an ordinary correction after a restart.
After a suspend or a step, the agent waits for a chrony reference that differs from the earlier reference.

Remove the separate age limit for chrony samples. The dispersion of chrony grows with that age.
The 500-millisecond limit includes the dispersion.

## Consequences

Each decision still uses its own fresh sample, and no decision projects an earlier sample.
A pause therefore cannot cause an early release.
`TestPausedSamplesDelayReleaseWithoutEarlyDisclosure` checks this property in the protocol model.

A pause can delay a release. The E bound of ADR 0013 requires evidence on two agents within the sampling gap.
An agent that pauses during a check-in is an unavailable agent under ADR 0012. The Bmax calculation does not change.
Operators must monitor readiness, because a pause has no time limit.

An agent does not observe a clock step that occurs while it is stopped.
Chrony detects a step above ten seconds. It finds a smaller step only at its next measurement.
The earlier age limit also did not detect that smaller step.

A latch from an earlier version remains permanent, because its journal does not record the cause.
This ADR replaces the clock-failure rule in the [production contracts](../research/switch-protocol/production-contracts.md).
Actual-host verification remains separate. This decision approves no production use of switches.
