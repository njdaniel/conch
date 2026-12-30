These fixtures are four original sentences synthesized in memory with eSpeak NG
1.51. The original text and generated PCM are distributed under the repository's
AGPL-3.0-only license. The synthesizer uses built-in formant voices. Its program
and voice files are separate from the generated PCM. [eSpeak NG](https://github.com/espeak-ng/espeak-ng)

| File | Voice | Words per minute | Text |
|---|---|---:|---|
| `near-a.mulaw` | `en-us` | 167 | Please put the blue folder beside the stack of papers. |
| `near-b.mulaw` | `en-us` | 167 | We can check the notes before the next delivery arrives. |
| `far-a.mulaw` | `en+f3` | 179 | The garden path bends around the old wooden fence. |
| `far-b.mulaw` | `en+f3` | 179 | Watch how quickly the clouds move over the hill. |

Each file is headerless G.711 mu-law at 12 kHz mono, zero-padded to a whole 10 ms
frame. Before encoding, we trimmed leading and trailing quiet at 25 out of
32768 with an 80-sample margin and resampled the synthesizer's 22.05 kHz PCM
with a Hann-windowed sinc. The four files occupy 129,240 bytes. The test
decodes and interpolates them to 48 kHz in process. The two voices provide
different pitch and timing, with vowels, consonants and pauses.

In `near-a`, the synthesizer places “beside” at 1,294 ms, “the” at 1,698 ms,
“stack” at 1,810 ms and “of” at 2,171 ms, measured from the trimmed start.
