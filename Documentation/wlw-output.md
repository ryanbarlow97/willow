---
label: output
summary: Record and check the provenance of outputs
---
## NAME

wlw-output - Record and check the provenance of outputs

## SYNOPSIS

```synopsis
wlw output record <file> --program <program>
                  [--input <name>=<file>]... [--log <file>]
                  [--as <repo-path>] [--env <key>=<value>]...
wlw output list [<path>]
```

## DESCRIPTION

Datasets and rendered outputs (`.xpt`, `.sas7bdat`, `.rtf`, `.pdf`) are not stored in Willow.
Instead, after a run you *record* each output: its content hash, the exact program and
dependencies that produced it, the hashes of its inputs, the run log and the environment.
`wlw output list` then tells you, at any time, whether each output is still current.

`record` refuses to run if the program or any of its declared dependencies has uncommitted
changes, and the server re-checks that every pin matches committed content, so an output can
never be attributed to code that was not under version control. Files are hashed as streams,
so multi-gigabyte datasets are fine. The log is uploaded; the output and input files are not.

`list` shows the latest record of every output under a path with its status:

`stale`
:   The program or a dependency changed since the run, or an input that is itself a recorded
    output (for example ADSL feeding ADAE) has been regenerated or is itself stale. Run it
    again.

`unvalidated`
:   The code is current but was not validated at that revision, or an upstream output is
    unvalidated.

`validated`
:   Produced by exactly the validated program and dependencies, from validated upstream
    outputs.

Raw data from outside Willow (EDC extracts, external SDTM) is identified only by hash and
location; a changed external file is detected when the next run records a different hash.
See [willowprovenance(7)](/docs/willowprovenance).

## OPTIONS

`--program` _&lt;program&gt;_
:   The program that produced the output.

`--input` _&lt;name&gt;_=_&lt;file&gt;_
:   An input dataset; repeat for each. Its hash and absolute location are recorded.

`--log` _&lt;file&gt;_
:   The run log, uploaded and kept with the record.

`--as` _&lt;repo-path&gt;_
:   The repository path to record the output under. Defaults to the output's path inside
    the working copy.

`--env` _&lt;key&gt;_=_&lt;value&gt;_
:   Extra environment details, such as the SAS version or the data cut. The operating
    system, host and working copy revision are always recorded.

## EXAMPLES

```
$ sas adam/adae.sas
$ wlw output record data/adam/adae.xpt --program adam/adae.sas \
      --input adsl=data/adam/adsl.xpt --input ae=data/sdtm/ae.xpt \
      --log logs/adae.log --env sas=9.4M8 --env datacut=DC2
Recorded CPD4417/STUDY201/CSR/data/adam/adae.xpt from CPD4417/STUDY201/CSR/adam/adae.sas@r4: unvalidated
$ wlw output list
stale        CPD4417/STUDY201/CSR/output/t_14_3_1_teae.rtf  ...@r5  program changed in r9
```

## SEE ALSO

[willowprovenance(7)](/docs/willowprovenance), [wlw-qc(1)](/docs/wlw-qc)
