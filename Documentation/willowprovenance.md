---
label: willowprovenance
summary: Output provenance: which code and inputs produced each output
kind: guide
section: 7
---
## NAME

willowprovenance - Output provenance: which code and inputs produced each output

## DESCRIPTION

A table in a clinical study report is only trustworthy if you can say which program produced
it, at which revision, from which data, and whether anything has changed since. Willow
records this for every output with [wlw-output(1)](/docs/wlw-output) and keeps the answer
current.

## A RUN RECORD

Each `wlw output record` stores, append-only:

- the output's repository path and SHA-256 content hash;
- the program, pinned to the revision and content hash that ran (it must be committed);
- every declared dependency, pinned the same way;
- each input's name, content hash and location;
- the run log (uploaded) and the environment (operating system, host, and anything passed
  with `--env`, such as the SAS version or data cut);
- who ran it and when.

A digest of the whole record is written into the audit chain, so a record cannot be changed
without [willow-verify(1)](/docs/willow-verify) reporting it.

## STATUS

The server derives each output's status from the current state of the repository, each time
it is asked ([wlw-output(1)](/docs/wlw-output) `list`):

| Status | Meaning |
|---|---|
| `stale` | The program or a dependency has changed since the run, the program now declares a dependency the run did not record, or an input that is itself a recorded output has been regenerated or is stale. |
| `unvalidated` | The code is current but was not validated at that revision, or an upstream output is unvalidated. |
| `validated` | Produced by exactly the validated program and dependencies, from validated upstream outputs. |

Lineage is followed through recorded outputs: ADSL feeds ADAE, which feeds the adverse event
tables. Regenerating ADSL makes every downstream output stale until it is rerun.

## LIMITS

Willow does not store datasets or rendered outputs, only their hashes. Raw data delivered from
outside (EDC extracts, external SDTM) is identified by hash and location only, so a changed
external file is detected when the next run records a different hash, not before.

## SEE ALSO

[wlw-output(1)](/docs/wlw-output), [willowqc(7)](/docs/willowqc)
