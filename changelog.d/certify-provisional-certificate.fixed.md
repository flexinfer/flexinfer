`flexinfer certify render` no longer publishes a provisional GPUProfile certificate as proven. A
complete `flexinfer.ai/backend-certificate-<backend>-<capability>` triple whose `-evidence` is the
anchor of a validation-matrix row without a verdict (a `pending` kill-test) now renders as
`experimental`, `evidenced: false`, with the row's decision and id and a note that the certificate is
provisional. Certificates citing a row with a verdict, or evidence that is not a matrix anchor,
render as before.
