#!/usr/bin/env bash
# The Ubuntu 24.04 packages the services need; everything else is in this folder.
#
#   sudo ./install-deps.sh
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update
apt-get install -y --no-install-recommends ca-certificates curl bzip2 tesseract-ocr \
  libavcodec60 libavformat60 libavutil58 libswscale7 libmp3lame0 libgomp1
