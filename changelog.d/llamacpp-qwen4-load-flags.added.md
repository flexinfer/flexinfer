The llama.cpp backend renders five new opt-in `spec.config` keys, so a Qwen4 GGUF lane no longer needs a
`config.command` bash wrapper: `overrideTensor` (`--override-tensor`, a list or comma-separated string
joined into one flag, e.g. `per_layer_token_embd=CPU`), `loadMode` (`--load-mode`), `lazyMode`
(`--lazy-mode`), `reasoning` (`--reasoning on|off|auto`, separate from `reasoningFormat` and
`reasoningBudget`) and `ple` (`--ple`, extra GGUF files; relative paths resolve against the model's cache
directory like `ggufFile` and are added to the `HF://` download and the cache stage's required files).
Bare YAML `on`/`off` values for `lazyMode` and `reasoning` decode as booleans and render as `on`/`off`.
Flag names were checked against llama.cpp `common/arg.cpp` at b13034; all but `--ple` also exist at
b11847, which aborts on `--ple`. A Model that sets none of these keys renders the same arguments as before,
in the controller's Deployments and in the runtime pod alike.
