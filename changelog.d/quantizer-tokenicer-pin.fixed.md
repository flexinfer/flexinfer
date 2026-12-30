The utility runtime image build pins `tokenicer` to 0.0.14, the last line that exports the `Tokenicer` class the pinned GPTQModel commit imports, so the quantizer layer's import check passes again.
