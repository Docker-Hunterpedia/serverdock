# ADR 0044: The slim agent does not unpack image layers

**Status:** accepted (ruling on plan 0045, security review of C2's design, point S5)

## Context

Docker keeps the files it already has for a layer ID an image claims, so a build that took over its builder could claim another app's layer. The panel therefore unpacks every layer of a built image and compares it with the claimed `diff_id`. The design had the receiving agent repeat this.

The slim agent's file may be 4,250,000 bytes gzipped (ADR 0042). Without plan 0045's receive side it is 4,182,685; with only the unpacking check linked in (a zstd decoder, mostly) it is 4,283,327.

## Decision

The agents do not unpack. Unpacking and the comparison of compressed layers' `diff_ids` happen on the panel only. Everything else is checked on both sides: the archive's form, every blob's hash and size, the manifests, the config's labels and processor, the loaded image's id, and the limits on size, time and disk. The full agent behaves like the slim one, so there is one set of rules for an agent.

## Consequences

- The slim agent stays under its limit; its memory has no decoder to run.
- An agent trusts the panel for the `diff_ids` of compressed layers. A panel that was taken over already decides which images run on that server.
- A builder cannot get past the panel: it never talks to the receiving server.
- Should the limit be raised later, the agent can take the panel's function as it is.
