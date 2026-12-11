# Launch video

A 51-second, 16:9 launch video for `hostctl`. [`launch-plan.md`](launch-plan.md) has
the storyboard and the reasoning behind it, and `share-copy.txt` has post text.

It follows the agent-condom explainer: one deterministic timeline in which every frame
is a pure function of time, drawn as SVG on a GitHub-dark palette. Captions sit at the
top left, a persistent element carries the story (here, a disk meter), and the end card
holds the URL. Remotion renders the frames and lays in the soundtrack.

- `src/timeline.js`: all timing and the data on screen. The picture and the soundtrack
  both read it.
- `src/scene.js`: `render(t)` returns the SVG of the frame at `t` seconds.
- `audio/make-audio.mjs`: synthesizes the music and sound effects from the same
  timeline into `public/launch-audio.wav`. It uses no samples and no network.
- `capture/record-sandbox.sh`: rebuilds the throwaway host that the on-screen verdicts
  and terminal output come from, and records each command's JSON.

## What on screen is real

The six worktrees, their gate verdicts, the review sheet's gate list, the `apply`
output and the `1.15 GB` all come from `record-sandbox.sh`. It ran `hostctl` built
from `main` (4f97c6c) against a fictional `~/code` with one worktree in each state.
The JSON is trimmed and `$HOME` is shortened to `~`. Run it yourself and the pid and
ref hashes will differ.

The rest is illustration. That covers the 30 extra worktree names in the opening,
the disk meter's levels and the `find … rm -rf` cleaner. The rules diff and the unit
names match `docs/going-unattended.md`.

## Render

Requires Node, Google Chrome and ffmpeg.

```sh
cd docs/video
npm install
npm run audio                                    # public/launch-audio.wav
export CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
npx remotion render src/index.ts Launch out/render.mp4 --concurrency=8

# poster frame (the settled gates table) baked in as frame 0, audio at -1 dB
ffmpeg -ss 24.0 -i out/render.mp4 -frames:v 1 -q:v 2 out/launch.jpg
ffmpeg -i out/render.mp4 -i out/launch.jpg \
  -filter_complex "[0:v][1:v]overlay=enable='eq(n,0)'[v]" -map "[v]" -map 0:a \
  -c:v libx264 -crf 16 -preset slow -pix_fmt yuv420p -af volume=-1dB \
  -c:a aac -b:a 192k -movflags +faststart out/hostctl-launch-16x9.mp4

# README GIF: 1.25x, 800 px, 12 fps (same recipe as agent-condom)
ffmpeg -i out/render.mp4 -vf "setpts=PTS/1.25,fps=12,scale=800:-1:flags=lanczos,split[a][b];[a]palettegen=max_colors=128:stats_mode=diff[p];[b][p]paletteuse=dither=bayer:bayer_scale=4:diff_mode=rectangle" \
  -loop 0 out/hostctl-explainer.gif

# contact sheets for review
./keys.sh out/hostctl-launch-16x9.mp4 keys/final 1.5 7.4 10 14.2 21 24 27.2 30.6 38.2 45.5 48.5
```

For a single frame, use `npx remotion still src/index.ts Launch f.png --frame=720`.
`npm run studio` opens Remotion Studio for scrubbing.

## Editing

The `T`, `R`, `A` and `U` tables in `src/timeline.js` set the timing. A changed time
moves the picture and the sounds together, so run `npm run audio` after any timing
edit. `ROWS` sets the worktrees and verdicts, and the captions live in each scene
function in `src/scene.js`.
