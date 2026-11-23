package com.riaddeveloper.aixfy.annotationprocessor.emit

import com.charleskorn.kaml.Yaml
import com.riaddeveloper.aixfy.annotationprocessor.model.AixfyYaml
import java.io.FileInputStream
import java.nio.file.Paths

// Loads aixfy.yml (searched in order aixfy.yml, aixfy.yaml,
// AIXFY.yml, AIXFY.yaml — first existing; default aixfy.yml if
// none, whose subsequent open then fails). Parsed with kaml
// strictMode=false: unknown keys are tolerated — do NOT switch
// to strict; Go is strict and rejects unknown keys separately.
internal fun loadYaml(projectRoot: String): AixfyYaml {
    val pp = Paths.get(projectRoot)
    // Go accepts AIXFY.yml / AIXFY.yaml too, so the processor must look
    // for those as well, or a project using the uppercase name fails here.
    val cfg = listOf("aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml")
        .map { pp.resolve(it).toFile() }
        .firstOrNull { it.exists() }
        ?: pp.resolve("aixfy.yml").toFile()

    val yp = Yaml(configuration = Yaml.default.configuration.copy(strictMode = false))
    return FileInputStream(cfg).use { stream ->
        yp.decodeFromStream(AixfyYaml.serializer(), stream)
    }
}
