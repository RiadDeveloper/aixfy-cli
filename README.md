# Aixfy

**Build MIT App Inventor extensions the easy way.**

Aixfy is a command-line tool for building MIT App Inventor extensions. Write your extension in Java, Kotlin, or Xtend, run one command, and get a ready-to-import `.aix` file — manifest, blocks, documentation, and icon included.

Extensions built with Aixfy come out much smaller than with other tools.

## Install

**Linux / macOS**

```sh
curl -fsSL https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli/main/install.sh | bash
```

**Windows** (PowerShell)

```powershell
irm https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli/main/install.ps1 | iex
```

The installer puts `aixfy` in `~/.aixfy` on Linux/macOS and `%USERPROFILE%\.aixfy` on Windows, and adds it to your PATH. Restart your terminal afterwards, then check everything with:

```sh
aixfy doctor
```

**Requirements:** a JDK, version 11 or newer. The installer detects it and tells you if it's missing. It never installs a JDK for you.

## Quick start

Create a new extension project:

```sh
aixfy create MyExtension --package com.example.myextension --author "Your Name" --language java
cd MyExtension
```

Build it:

```sh
aixfy build
```

You'll find `out/MyExtension.aix` in your project. In MIT App Inventor, go to **Extensions → Import extension** and select the file. Your blocks show up in the palette, ready to use.

## Commands

| Command | What it does |
| ------- | ------------ |
| `aixfy create` | Scaffold a new extension project |
| `aixfy build` | Build the project into a `.aix` file |
| `aixfy doctor` | Check your JDK, tools and setup |
| `aixfy upgrade` | Update aixfy and its tool files |
| `aixfy deps` | Manage project dependencies |
| `aixfy ide` | Generate editor files for VS Code, IntelliJ and Eclipse |
| `aixfy test` | Run the project's tests |
| `aixfy clean` | Remove build outputs |
| `aixfy version` | Show the installed version |

Run `aixfy --help` for the full list, and `aixfy <command> --help` for details on any command.

## Updating

```sh
aixfy upgrade
```

This updates the `aixfy` binary and its tool files to the latest release. Your projects and downloaded dependencies are left untouched.

## Releases

Download the latest release here: https://github.com/RiadDeveloper/aixfy-cli/releases

Each release has builds for Windows, Linux, macOS (x86_64 and arm64), and Android (Termux).

## License

MIT — see [LICENSE](LICENSE).
