package com.riaddeveloper.aixfy.annotationprocessor

import com.riaddeveloper.aixfy.annotationprocessor.emit.DocsGen
import com.riaddeveloper.aixfy.annotationprocessor.emit.InfoGen
import com.riaddeveloper.aixfy.annotationprocessor.model.Ext
import shaded.org.json.JSONException
import java.io.IOException
import javax.xml.parsers.ParserConfigurationException
import org.xml.sax.SAXException

// Writes the two metadata files every build needs:
// `.AIXFY/build/raw/components.json` and
// `.AIXFY/build/raw/files/component_build_infos.json`.
// Thin facade over the two emit writers (DocsGen / InfoGen); the
// constructor still throws IllegalStateException when
// AIXFY_PROJECT_ROOT is unset, exactly as before — the processor
// constructs this inside a try and reports the failure as a
// compiler error.
class MetadataGenerator(
    extensions: List<Ext>,
) {
    private val docs = DocsGen(extensions)
    private val info = InfoGen(extensions)

    @Throws(IOException::class, JSONException::class)
    fun generateComponentsJson() {
        docs.gen()
    }

    @Throws(IOException::class, ParserConfigurationException::class, SAXException::class)
    fun generateBuildInfoJson() {
        info.gen()
    }
}
