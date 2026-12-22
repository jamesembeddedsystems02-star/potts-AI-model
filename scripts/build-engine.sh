#!/bin/bash
# usage: build.sh name variant cmake-args...
S=${LLAMA_DIR:?set LLAMA_DIR to a llama.cpp checkout}; N=$1; V=$2; shift 2; B=build/engine-$N; mkdir -p $B
cmake -G Ninja -S $S -B $B -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DGGML_NATIVE=OFF -DGGML_OPENMP=OFF -DGGML_RPC=ON -DGGML_LLAMAFILE=ON -DLLAMA_OPENSSL=OFF -DLLAMA_BUILD_TESTS=OFF -DLLAMA_BUILD_EXAMPLES=OFF -DLLAMA_BUILD_APP=OFF -DLLAMA_BUILD_UI=OFF -DLLAMA_USE_PREBUILT_UI=OFF -DLLAMA_BUILD_TOOLS=ON -DLLAMA_BUILD_SERVER=ON "$@" && ninja -C $B llama-server ggml-rpc-server || { echo "FAIL $N $V"; exit 1; }
O=engine/$N; mkdir -p $O; for f in llama-server ggml-rpc-server; do for x in "" .exe; do [ -f $B/bin/$f$x ] && cp $B/bin/$f$x $O/$f-$V$x; done; done; echo "OK $N $V"
