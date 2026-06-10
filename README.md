# Aixfy CLI

> A fast, offline, and portable extension builder for [MIT App Inventor 2](https://appinventor.mit.edu/).  
> Build `.aix` extension files from Java or Kotlin source code — entirely from the terminal.

---

## ✨ Features

- **100% Offline** — All compilers and libraries are bundled. No internet needed after the first sync.
- **Portable** — Drop it anywhere, no installation or global setup required.
- **Java & Kotlin** — Supports both languages for extension development.
- **Fast Builds** — Incremental compilation and smart dependency caching.
- **ProGuard Optimization** — Shrink and obfuscate your extension with a single flag.
- **Dependency Management** — Resolve and sync Maven dependencies automatically.

---

## 📋 Prerequisites

Before using Aixfy, make sure the following is installed on your system:

| Requirement | Minimum Version | Notes |
|---|---|---|
| **Java (JDK)** | Java 8 (JDK 8+) | Must be available in `PATH` or `JAVA_HOME` must be set |

> **Windows**: Download the JDK from [Adoptium](https://adoptium.net/) or [Oracle](https://www.oracle.com/java/technologies/downloads/).  
> **Linux/macOS**: Install via your package manager (e.g. `apt install default-jdk`, `brew install openjdk`).

To verify Java is installed correctly:
```bash
java -version
```

---

## 📥 Installation

### Step 1 — Download the release

Download the latest release archive for your platform from the [Releases](../../releases) page.

| Platform | File |
|---|---|
| Windows | `aixfy-windows.zip` |
| Linux | `aixfy-linux.tar.gz` |
| macOS | `aixfy-macos.tar.gz` |

### Step 2 — Extract the archive

Extract the downloaded archive to any folder you prefer. You will get a directory like this:

```
aixfy/
├── aixfy.exe       ← The CLI executable (aixfy on Linux/macOS)
└── lib/            ← Bundled compilers, tools, and libraries
    ├── libs/
    ├── tools/
    └── repository/
```

> ⚠️ **Do not move `aixfy.exe` out of this folder.** The CLI must stay alongside the `lib/` directory to work correctly.

### Step 3 — Add to PATH (optional but recommended)

To run `aixfy` from any directory in your terminal, add the extracted folder to your system `PATH`.

**Windows (PowerShell):**
```powershell
$env:PATH += ";C:\path\to\aixfy"
```
To make it permanent, add the folder via **System Properties → Environment Variables → Path**.

**Linux/macOS:**
```bash
export PATH="$PATH:/path/to/aixfy"
```
Add this line to your `~/.bashrc` or `~/.zshrc` to make it permanent.

---

## 🚀 Quick Start

### 1. Create a new extension project

```bash
aixfy create MyExtension -p com.example.myextension -l Java
```

| Flag | Description |
|---|---|
| `-p` | Your package name in reverse domain notation (e.g. `com.example`) |
| `-l` | Language: `Java` or `Kotlin` |

This scaffolds a new project directory with all the required files.

### 2. Sync dependencies

Navigate into your project directory and sync the required dev-dependencies on first use:

```bash
cd MyExtension
aixfy deps sync --dev-deps
```

> This only needs an internet connection **once**. After that, all dependencies are cached locally next to the CLI.

### 3. Build your extension

```bash
aixfy build
```

On a successful build, the `.aix` file is placed in the `out/` directory inside your project.

```
✨ ══════════════════════════════════════════════════ ✨
🎉            BUILD SUCCESSFUL!
✨ ══════════════════════════════════════════════════ ✨
  📦 Output:  out\com.example.myextension.aix (5.2 KB)
  ⏱️  Time:    3.1s
✨ ══════════════════════════════════════════════════ ✨
```

---

## 📖 All Commands

```
aixfy [command] [flags]
```

| Command | Description |
|---|---|
| `aixfy build` | Builds the extension project in the current directory |
| `aixfy build -o` | Builds with ProGuard optimization (shrinks & obfuscates) |
| `aixfy create [name]` | Scaffolds a new extension project |
| `aixfy clean` | Deletes old build files and caches |
| `aixfy deps sync` | Syncs all dependencies (dev + project) |
| `aixfy deps sync --dev-deps` | Syncs only the built-in dev tools (first-time setup) |
| `aixfy deps sync --project-deps` | Syncs only your extension's declared dependencies |
| `aixfy deps sync --force` | Forces a full re-sync of all dependencies |
| `aixfy deps tree` | Prints the full dependency graph of your project |
| `aixfy migrate` | Migrates an Aixfy v1 project to v2 format |
| `aixfy upgrade` | Upgrades the CLI to the latest version |
| `aixfy --version` | Prints the current CLI version |

---

## 🗂 Project Structure

After running `create`, your extension project looks like this:

```
MyExtension/
├── aixfy.yml           ← Project configuration
├── src/
│   └── com/example/myextension/
│       └── MyExtension.java   ← Your extension source code
├── deps/               ← Local .jar/.aar dependencies (optional)
└── assets/             ← Asset files to bundle in the extension
```

---

## ⚙️ Configuration (`aixfy.yml`)

Every project is configured via an `aixfy.yml` file in the project root:

```yaml
version: "1.0"
min_sdk: 7
homepage: https://github.com/your/repo
license: MIT
authors:
  - Your Name

# Add Maven coordinates for remote dependencies
dependencies:
  - com.squareup.okhttp3:okhttp:4.12.0

# Dependencies provided by the App Inventor runtime (compile-only)
provided_dependencies: []

# Custom Maven repositories
repositories: []

# Enable Java 8 desugaring (allows modern Java APIs on older Android)
desugar: false

# Kotlin compiler version (remove or leave empty for Java-only projects)
kotlin:
  compiler_version: "1.8.0"
```

---

## 🛠 Building from Source

If you'd like to build Aixfy yourself:

**Requirements:** Go 1.21+

```bash
git clone https://github.com/RiadDeveloper/aixfy-cli.git
cd aixfy-cli
go build -o aixfy.exe main.go
```

To package a full portable release:
```bash
.\package.bat
```

The ready-to-distribute package will be created in the `dist/` directory.

---

## 📄 License

This project is licensed under the [MIT License](LICENSE).
