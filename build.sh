#!/bin/sh
# Builds the package dist/LonelyStar.spk. All it needs is Docker.
# To get security updates for Chromium, run it again and install the new package on the NAS.
set -eu
cd "$(dirname "$0")"
docker build --pull --build-arg DAY="$(date +%F)" --build-arg VERSION="1.0.$(date +%y%m%d-%H%M)" --output dist .
ls -lh dist/LonelyStar.spk
