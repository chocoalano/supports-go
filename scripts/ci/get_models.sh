#!/usr/bin/env bash
# The two face models for tests, from the OpenCV Zoo, into models/face with their SHA-256 checked.
# The Windows package does the same with packaging/windows/get-models.ps1.
set -euo pipefail
cd "$(dirname "$0")/../.."

base=https://media.githubusercontent.com/media/opencv/opencv_zoo/48b10fa505aeb51fbd127fc60a5c660040e823b7/models
mkdir -p models/face
while read -r sha folder name; do
  curl -fsSL --retry 3 -o "models/face/$name" "$base/$folder/$name"
  echo "$sha  models/face/$name" | sha256sum -c -
done <<'LIST'
8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4 face_detection_yunet face_detection_yunet_2023mar.onnx
0ba9fbfa01b5270c96627c4ef784da859931e02f04419c829e83484087c34e79 face_recognition_sface face_recognition_sface_2021dec.onnx
LIST
