# Chromium, its libraries, the fonts and the Go compiler are Debian's own builds: from this
# image, or from Debian's repository, where apt checks the signatures.
FROM debian:trixie-slim AS build
ARG DAY
# A new DAY repeats this step and the ones after it, which brings in the latest security updates.
RUN echo "$DAY" && apt-get update && apt-get upgrade -y && apt-get install -y --no-install-recommends \
      chromium-headless-shell golang-go patchelf librsvg2-bin \
      fonts-noto-cjk fonts-noto-color-emoji fonts-liberation
COPY . /src
ARG VERSION
RUN /src/spk/assemble.sh "$VERSION"

# Run it on a system without glibc and fonts, to make sure that the package has all it needs.
FROM busybox:musl AS check
COPY --from=build /pkg /var/packages/LonelyStar/target
COPY --from=build /LonelyStar.spk /
RUN mkdir /var/packages/LonelyStar/var && FONTCONFIG_FILE=/var/packages/LonelyStar/target/chromium/fonts.conf HOME=/tmp \
      timeout 60 /var/packages/LonelyStar/target/chromium/chromium --no-sandbox --disable-gpu --dump-dom \
      'data:text/html,<script>document.write(6*7)</script>' 2>/dev/null | grep -q '42</body>'

FROM scratch
COPY --from=check /LonelyStar.spk /
