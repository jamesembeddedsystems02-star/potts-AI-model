#!/bin/bash
# Builds Potts.exe with the AI engine inside.
set -e
cd "$(dirname "$0")"; mkdir -p build core/enginefiles; rm -f core/enginefiles/*
cp engine/windows/*.exe core/enginefiles/
(cd core && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -tags embedengine -ldflags "-s -w -H windowsgui" -o ../build/Potts.exe .)
rm -rf core/enginefiles; ls -la build/Potts.exe
