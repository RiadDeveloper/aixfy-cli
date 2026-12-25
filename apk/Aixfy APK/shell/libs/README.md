# shell/libs

`xz.jar` is XZ for Java 1.9 (org.tukaani.xz, https://tukaani.org/xz/java.html),
copied from the local Ghidra 12.1.4 distribution
(`Ghidra/Framework/Project/lib/xz-1.9.jar`, SHA-256
`211b306cfc44f8f96df3a0a3ddaf75ba8c5289eed77d60d72f889bb855f535e5`).

XZ for Java is in the public domain; the author has placed all of its
code in the public domain, so it can be used and redistributed freely.

The app uses it at setup time to stream-extract the solid `.tar.xz`
payloads (CLI bundle, Termux bootstrap, native toolchain) instead of
staging large zips. `aixfy package-apk` puts this jar on the shell's
javac classpath and dexes it into the APK with the shell classes.
