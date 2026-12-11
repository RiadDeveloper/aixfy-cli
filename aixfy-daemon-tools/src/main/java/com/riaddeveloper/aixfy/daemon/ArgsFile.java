// ArgsFile — parses the one-arg-per-line args files the aixfy
// CLI writes (see writeArgsFile in pkg/commands/build.go).
//
// Format: one argument per line. An argument containing a space
// is double-quoted on its line, with an inner double quote
// escaped as \". Backslashes are converted to forward slashes by
// the writer before quoting, so a quoted line carries no raw
// backslash except before a quote — but the parser is liberal
// and treats \x as x for any x, so a stray backslash never
// corrupts an argument. Empty lines are skipped. This is the
// exact format javac's own @argfile expansion accepts for these
// files (the cold javac path runs `javac @file` on the same
// file), minus javac's # comments, which the writer never emits.
package com.riaddeveloper.aixfy.daemon;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.List;

final class ArgsFile {
    private ArgsFile() {}

    static String[] parse(File file) throws IOException {
        List<String> args = new ArrayList<>();
        for (String line : Files.readAllLines(file.toPath(), StandardCharsets.UTF_8)) {
            if (line.isEmpty()) continue;
            if (line.charAt(0) == '"') {
                StringBuilder sb = new StringBuilder();
                int i = 1;
                while (i < line.length()) {
                    char c = line.charAt(i);
                    if (c == '\\' && i + 1 < line.length()) {
                        sb.append(line.charAt(i + 1));
                        i += 2;
                    } else if (c == '"') {
                        break;
                    } else {
                        sb.append(c);
                        i++;
                    }
                }
                args.add(sb.toString());
            } else {
                args.add(line);
            }
        }
        return args.toArray(new String[0]);
    }
}
