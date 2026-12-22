#!/bin/bash
# Builds a signed APK without Gradle. Needs: ANDROID_JAR, AAPT2, R8_JAR, KEYSTORE dir, apksigtool.
set -eo pipefail
unset _JAVA_OPTIONS
cd "$(dirname "$0")"; O=build/android; rm -rf $O; mkdir -p $O/{gen,cls,dex,apk/lib/arm64-v8a}
(cd core && CGO_ENABLED=0 GOOS=android GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o ../$O/apk/lib/arm64-v8a/libpotts.so .)
for p in llama-server ggml-rpc-server; do for v in base fast; do cp engine/android/$p-$v $O/apk/lib/arm64-v8a/lib${p//-/_}_$v.so; done; done
$AAPT2 compile --dir android/res -o $O/res.zip
$AAPT2 link -I $ANDROID_JAR --manifest android/AndroidManifest.xml --java $O/gen -o $O/base.apk $O/res.zip
javac -nowarn --release 8 -cp $ANDROID_JAR -d $O/cls $(find android/src $O/gen -name '*.java')
java -cp $R8_JAR com.android.tools.r8.D8 --release --min-api 26 --lib ${D8_LIB:-$ANDROID_JAR} --output $O/dex $(find $O/cls -name '*.class')
cp $O/dex/classes.dex $O/apk/; cp $O/base.apk $O/u.apk; (cd $O/apk && zip -q -r -D ../u.apk classes.dex lib)
python3 scripts/zipalign.py $O/u.apk $O/a.apk
python3 scripts/sign_apk.py $O/a.apk build/Potts.apk
ls -la build/Potts.apk
