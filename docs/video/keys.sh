#!/bin/sh
# Usage: ./keys.sh VIDEO OUTDIR t1 t2 ...  -> one PNG per time + contact sheets (3x3, labelled)
set -e
v=$1; d=$2; shift 2; mkdir -p "$d"; rm -f "$d"/k-*.png "$d"/sheet-*.png
i=0
for t in "$@"; do
  n=$(printf '%03d' $i)
  ffmpeg -loglevel error -y -ss "$t" -i "$v" -frames:v 1 -vf "scale=640:360" "$d/k-$n.png"
  i=$((i+1))
done
ffmpeg -loglevel error -y -pattern_type glob -i "$d/k-*.png" -vf "tile=3x3:padding=6:color=white" "$d/sheet-%02d.png"
ls "$d"/sheet-*.png
