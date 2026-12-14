The speaker lane `pyannote-diarization-radeonvii` gets a 3600 s first-byte budget, up from 900 s. pyannote answers only
when the whole file is diarized, at about 0.178 of the recording's length, so 900 s cut every recording over about 84
minutes; the diarize job then retried the cut step every ~15 minutes until `FLEXINFER_JOBS_MAX_WAIT` (6 h) and failed
(one job on 2026-12-13, 03:12-09:07 UTC). 3600 s covers a 3-hour recording's step (~1,923 s) 1.87 times. A new proxy test
loads every deployed `flexinfer.ai/lane-first-byte-budget` the way the proxy does, because a value without a unit is
silently run at the 120 s default (`internal/proxy/deployed_lane_budget_test.go`,
`deploy/models/pyannote-diarization-radeonvii.yaml`).
