# Potts

An AI assistant that runs on one phone, one PC, or several devices working as one pool. It works offline, without an account.

Version 0.4.0 is a tested prototype with hardened code. See "Not proven yet" before relying on it.

[![Open In Colab](https://colab.research.google.com/assets/colab-badge.svg)](https://colab.research.google.com/github/jamesembeddedsystems02-star/potts-AI-model/blob/main/colab/Potts_Chat.ipynb) Chat with a Hugging Face model on Google's free GPU.

Download the apps from [Releases](https://github.com/jamesembeddedsystems02-star/potts-AI-model/releases).

## Use it

- **Windows (64-bit):** open `Potts.exe`. Windows may warn because the file has no paid publisher certificate.
- **Android 8 or later (64-bit ARM):** open `Potts.apk` and allow installing from this source.
- On first start Potts downloads its light model (507 MB), then works offline. On mobile data it asks first.
- **Connect devices:** on the PC open Devices, Start a pool here. On the phone open Devices, Find a pool, Join. Check that both show the same number and confirm on both. Allow Potts on *private* networks if Windows Firewall asks.

## Modes

| Mode | What answers |
|---|---|
| Fast | The quickest free device |
| Smart | The free device with the largest model |
| Code | The device with the best coding model. Potts tests the result and repairs errors, up to twice |
| Online | OmniRoute, if it runs on the PC. Falls back to your devices |
| Gemini | Opens Google Gemini in your browser with your question copied |

## Library

- **Models:** install and uninstall the suggested models, or search Hugging Face for any GGUF chat model. Sizes that do not fit the device are blocked.
- **Large:** free large models that run at OpenRouter after a sign-in there (Google accounts work). Potts only sends requests to models whose price is zero.
- **Skills:** 13 built-in instructions such as Story writer and Translator, and your own.
- **Plugins:** small web apps in one HTML file. Make them in Code mode or open a file. They run sealed, without internet, files or stored data.
- **Sites:** free AI websites that open in the browser.

**Online and offline:** the Library sets where chats run.

- *I choose:* only the Online button uses the internet.
- *Automatic:* a free online model answers when there is internet, your own models answer otherwise. The On device box keeps a chat private. Batch jobs and other programs always stay on your devices.
- *Offline only:* chats never leave your devices.

Search accepts a name or a Hugging Face link. Each result can be installed for offline use, and some can also run online for free, when OpenRouter offers the same model at no cost. Hugging Face itself charges for online use, so it is only an optional service under Settings. Models too large for one device can be installed on the pool host and run in combined mode.

**Google Colab:** the Colab button opens Hugging Face's example for a model, or saves a Potts chat notebook with the model filled in (Upload it in Colab, then Runtime, Run all). It uses Ollama inside the Colab session. Potts does not connect to Colab in the background: Google does not allow free Colab to act as a server, proxy or distributed worker.

**Automatic models:** when you code, write or use Read aloud, Potts fetches the model that suits the task (Wi-Fi only, up to 3 GB, with 2 GB of storage left over). It uninstalls models it fetched itself after two weeks unused, when too slow, or when under 1 GB of storage is left. It never removes models you installed or chose, or the last chat model.

**Read aloud** uses the ZONOS3-Mini voice model if installed here or on the pool host, otherwise the voice built into the device.

## Code mode

Describe an app or script. Potts writes the whole program, continues it if it was cut off, tests it, and asks the model to fix what failed.

- **Web apps and games** run unseen in a sealed frame. Errors, endless loops and missing files are caught. Press Run to try them.
- **Python, Go and JSON** get a syntax check. Python needs Python on this PC or on the PC that hosts the pool.
- **Other languages** are not checked, and Potts says so.
- A passed test means the code runs, not that it does what you asked.

Coding models: Qwen2.5-Coder 1.5B on phones and small PCs, Qwen 3.5 4B from 10 GB memory, Qwen3-Coder 30B from 32 GB.

## Build

Needs Go 1.24+, Java 17+, Python 3 with `ziglang` and `cryptography`, CMake, Ninja, and a llama.cpp checkout.

    export LLAMA_DIR=/path/to/llama.cpp     # 0.1.0 used commit 107750a with llama_apply_app_manifests() commented out in CMakeLists.txt
    scripts/build-engine.sh android fast -DCMAKE_TOOLCHAIN_FILE=$PWD/scripts/arm.cmake -DGGML_CPU_ARM_ARCH=armv8.2-a+dotprod+fp16
    scripts/build-engine.sh android base -DGGML_CPU_ARM_ARCH=armv8-a
    scripts/build-engine.sh windows fast -DCMAKE_TOOLCHAIN_FILE=$PWD/scripts/win.cmake -DGGML_AVX2=ON -DGGML_FMA=ON -DGGML_F16C=ON -DGGML_BMI2=ON -DGGML_AVX=ON -DGGML_SSE42=ON
    ./build-windows.sh
    AAPT2=... ANDROID_JAR=... R8_JAR=... ./build-android.sh

Tests: `cd core && go test -race ./...`, and `tests/pool_test.py` for a three-device pool on one computer.

## Not proven yet

- Speed, answer quality and code quality on real phones and PCs.
- The voice model, the Hugging Face search and the OpenRouter sign-in against the live services. They were tested against local stand-ins.
- The Colab notebook on a real Colab GPU. Its chat step was run against a stand-in.
- Battery use, and whether a phone maker's battery saver stops Potts in the background.
- Combined mode over real Wi-Fi.

Design: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), [docs/SECURITY.md](docs/SECURITY.md), [docs/SAFETY.md](docs/SAFETY.md).

Third-party parts: llama.cpp (MIT) runs the models. Qwen 3.5 models (Apache 2.0) are downloaded from Hugging Face, converted by Unsloth. OmniRoute (MIT) is optional and separate. Full texts: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
