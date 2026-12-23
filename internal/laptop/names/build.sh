#!/usr/bin/env bash
# Builds names.jar, which is embedded in the ploceus binary. The provider needs Java 18; on older versions it stays unused.
set -euo pipefail
cd "$(dirname "$0")"; t=$(mktemp -d); trap 'rm -r "$t"' EXIT
javac --release 8 -Xlint:-options -d "$t" Agent.java
javac --release 18 -d "$t" Names.java
mkdir -p "$t/META-INF/services"; echo dev.ploceus.names.Names > "$t/META-INF/services/java.net.spi.InetAddressResolverProvider"
printf 'Premain-Class: dev.ploceus.names.Agent\n' > "$t/manifest"
jar --create --file names.jar --date=2026-01-01T00:00:00Z --manifest "$t/manifest" -C "$t" dev -C "$t" META-INF
