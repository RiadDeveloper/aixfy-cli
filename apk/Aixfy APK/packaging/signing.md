# Signing the Aixfy APK

`aixfy package-apk` never builds an unsigned APK. It signs one of
two ways:

## Release signing

Put the release keystore at `signing/apk-release.keystore` (repo
root — that directory holds no keystore yet) and pass it:

```
aixfy package-apk --keystore signing/apk-release.keystore
```

The password comes from `--keystore-pass` or the
`AIXFY_APK_KEYSTORE_PASS` environment variable (the flag wins when
both are given); `--key-pass` defaults to the keystore password
and `--key-alias` defaults to `AndroidKey`. Create the keystore
with that alias, or pass `--key-alias` for the alias it actually
has. The password is never printed or stored anywhere by the
command.

**Never commit the keystore.** `signing/` is gitignored, and the
release script only ever reads the file — it never adds it to any
archive. A private repo is not safe storage for a keystore either:
anyone with repo access gets it, git history keeps it forever
even after deletion, and a password sitting in the repo next to
it makes the key effectively open. The safer place is a GitHub
Actions secret, read at release time and never committed. The
repo location was decided anyway, so this stands — just don't
also put the password in the repo.

## Debug signing

Without a release keystore, pass `--debug`:

```
aixfy package-apk --debug
```

This generates a debug keystore on first use at
`~/.aixfy/apk-debug.keystore` (outside the repo, alias
`AndroidKey`, password `android`) and reuses it afterwards, so
rebuilds keep the same signature and install over each other. A
debug-signed APK is for installing and testing only — do not
distribute it as a release. The release script builds one
automatically (with a loud warning) when no release keystore is
present, so the owner can test now and release-sign later.

## Key rotation

If the release key is ever compromised or lost, generate a new
keystore, replace `signing/apk-release.keystore`, and bump
`versionCode` in `version.txt`. Note that Android treats a new
signing key as a different app: users on the old key cannot
upgrade in place — they must uninstall first. There is no way
around that, so guard the release keystore and its password
accordingly.
