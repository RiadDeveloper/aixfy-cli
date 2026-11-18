package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.Asset
import com.google.appinventor.components.annotations.Options
import com.google.appinventor.components.common.Default
import com.riaddeveloper.aixfy.annotationprocessor.util.cleanTypeName
import shaded.org.json.JSONArray
import shaded.org.json.JSONObject
import java.io.File
import java.lang.reflect.Method
import java.net.URLClassLoader
import java.nio.file.Paths
import javax.lang.model.element.AnnotationMirror
import javax.lang.model.element.AnnotationValue
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import javax.lang.model.type.DeclaredType
import javax.lang.model.type.MirroredTypeException
import javax.lang.model.type.TypeKind
import javax.lang.model.type.TypeMirror
import javax.lang.model.util.Elements

enum class AixfyHelperType {
    OPTION_LIST, ASSET;

    companion object {
        /**
         * Annotation mirrors on [element] itself and, for methods, on its
         * return type. @Options and @Asset are TYPE_USE annotations, so
         * when written on a return type (`public @Options(X.class) String
         * foo()`) they live on the return type, not on the method element
         * — plain getAnnotation() never sees them. MIT reads the mirrors
         * the same way (ComponentProcessor.hasOptionListHelper).
         */
        private fun mirrorsOf(element: Element): List<AnnotationMirror> {
            val mirrors = element.annotationMirrors.toMutableList()
            if (element is ExecutableElement) {
                mirrors += element.returnType.annotationMirrors
            }
            return mirrors
        }

        fun findMirror(element: Element, simpleName: String): AnnotationMirror? =
            mirrorsOf(element).firstOrNull {
                it.annotationType.asElement().simpleName.toString() == simpleName
            }

        fun tryFrom(element: Element): AixfyHelperType? {
            if (element.getAnnotation(Asset::class.java) != null || findMirror(element, "Asset") != null) {
                return ASSET
            }
            if (element.getAnnotation(Options::class.java) != null || findMirror(element, "Options") != null) {
                return OPTION_LIST
            }
            val type = if (element is ExecutableElement) element.returnType else element.asType()
            return if (type.kind == TypeKind.DECLARED) {
                val el = (type as DeclaredType).asElement() as TypeElement
                val isOptionList = el.interfaces.any {
                    val ty = (it as DeclaredType).asElement() as TypeElement
                    ty.simpleName.toString() == "OptionList"
                }
                if (isOptionList) OPTION_LIST else null
            } else {
                null
            }
        }
    }
}

data class AixfyHelper(
    val type: AixfyHelperType,
    val data: AixfyHelperData,
) {
    fun asJsonObject(): JSONObject {
        return JSONObject()
            .put("type", type.toString())
            .put("data", data.asJsonObject())
    }

    companion object {
        /**
         * The enum TypeElement named by an @Options annotation on [element]
         * — either a declaration annotation (parameters) or a TYPE_USE
         * annotation on a method's return type. Null when there is none.
         */
        private fun optionsEnumElement(element: Element): Element? {
            element.getAnnotation(Options::class.java)?.let {
                try {
                    // This will always throw MirroredTypeException at compile time.
                    // For more info: https://stackoverflow.com/a/10167558/12401482
                    it.value
                } catch (e: MirroredTypeException) {
                    return (e.typeMirror as DeclaredType).asElement()
                }
            }
            val mirror = AixfyHelperType.findMirror(element, "Options") ?: return null
            for ((key, value) in mirror.elementValues) {
                if (key.simpleName.toString() == "value") {
                    val v = value.value
                    if (v is DeclaredType) return v.asElement()
                }
            }
            return null
        }

        /**
         * The extension filter of an @Asset annotation on [element], from a
         * declaration annotation or a return-type TYPE_USE annotation.
         * Empty when there is no annotation or no filter.
         */
        private fun assetFilter(element: Element): Array<String> {
            element.getAnnotation(Asset::class.java)?.let { return it.value }
            val mirror = AixfyHelperType.findMirror(element, "Asset") ?: return arrayOf()
            for ((key, value) in mirror.elementValues) {
                if (key.simpleName.toString() == "value") {
                    val list = value.value as? List<*> ?: return arrayOf()
                    return list.map { (it as AnnotationValue).value.toString() }.toTypedArray()
                }
            }
            return arrayOf()
        }

        fun tryFrom(element: Element): AixfyHelper? {
            val helperType = AixfyHelperType.tryFrom(element)
            return when (helperType) {
                AixfyHelperType.ASSET -> {
                    AixfyHelper(
                        type = helperType,
                        data = AssetData(assetFilter(element))
                    )
                }

                AixfyHelperType.OPTION_LIST -> {
                    // effectiveElement is the enum TypeElement used to resolve options.
                    // When @Options is present, the annotated element's own type may be a
                    // primitive wrapper (String, int, etc.). We must use the enum type from
                    // the annotation instead.
                    val enumElem = optionsEnumElement(element)
                    val effectiveElement: Element
                    val optionListEnumName: String

                    if (enumElem != null) {
                        effectiveElement = enumElem
                        optionListEnumName = effectiveElement.asType().toString()
                    } else if (element is ExecutableElement) {
                        // Native enum return type: the method's return type IS the enum
                        effectiveElement = element
                        optionListEnumName = element.returnType.toString()
                    } else {
                        // Native enum parameter: the parameter's type IS the enum
                        effectiveElement = element
                        optionListEnumName = element.asType().toString()
                    }

                    val data = if (AixfyHelperSingleton.optionListCache.containsKey(optionListEnumName)) {
                        AixfyHelperSingleton.optionListCache[optionListEnumName]!!
                    } else {
                        OptionListData(effectiveElement).apply {
                            AixfyHelperSingleton.optionListCache.putIfAbsent(optionListEnumName, this)
                        }
                    }

                    AixfyHelper(helperType, data)
                }

                else -> null
            }
        }
    }
}

abstract class AixfyHelperData {
    abstract fun asJsonObject(): JSONObject
}

class AssetData(private val fileExtensions: Array<String> = arrayOf()) : AixfyHelperData() {
    override fun asJsonObject(): JSONObject {
        return if (fileExtensions.isEmpty())
            JSONObject()
        else
            JSONObject().put("filter", JSONArray().apply {
                for (ext in fileExtensions) {
                    this.put(ext)
                }
            })
    }
}

internal object AixfyHelperSingleton {
    /**
     * Set once per compile from AixfyProcessor.init. Lets OptionListData
     * read enum constants' Javadoc comments (Elements.getDocComment).
     * Null until init runs; option descriptions fall back to "" then.
     */
    var elementUtils: Elements? = null

    /**
     * This stores [OptionListData]s of enums that have already been processed.
     */
    val optionListCache = mutableMapOf<String, OptionListData>()

    val loader: ClassLoader

    init {
        val classesDir = Paths.get(System.getenv("AIXFY_PROJECT_ROOT"), ".AIXFY", "build", "classes")
        val libDir = Paths.get(System.getenv("AIXFY_HOME"), "libs")

        val annotationsJar = Paths.get(libDir.toString(), "annotations.jar")
        val runtimeJar = Paths.get(libDir.toString(), "runtime.jar")

        val urls = mutableListOf(
            classesDir.toUri().toURL(),
            annotationsJar.toUri().toURL(),
            runtimeJar.toUri().toURL()
        )

        // The jars the extension compiles against, passed by the build as
        // AIXFY_DEPENDENCY_CLASSPATH (OS path-separator joined). An
        // OptionList enum may come from a dependency instead of the
        // project's own sources — without these jars it fails to load.
        val depCp = System.getenv("AIXFY_DEPENDENCY_CLASSPATH")
        if (!depCp.isNullOrBlank()) {
            for (part in depCp.split(File.pathSeparator)) {
                if (part.isNotBlank()) {
                    urls += Paths.get(part).toUri().toURL()
                }
            }
        }

        loader = URLClassLoader(
            urls.toTypedArray(),
            AixfyHelperSingleton::class.java.classLoader
        )

        // An open URLClassLoader keeps its jars locked on Windows, so they
        // cannot be deleted or replaced while the compiler JVM lives.
        // Close it when the JVM exits.
        Runtime.getRuntime().addShutdownHook(Thread {
            try {
                (loader as? URLClassLoader)?.close()
            } catch (_: Exception) {
                // Nothing useful to do at shutdown.
            }
        })
    }
}

class OptionListData(private val element: Element) : AixfyHelperData() {

    data class Option(
        val deprecated: Boolean,
        val name: String,
        val value: String,
        val description: String,
    ) {
        fun asJsonObject(): JSONObject {
            return JSONObject()
                .put("name", name)
                // MIT emits this as a string ("true"/"false") and the
                // Designer filters on a string comparison
                // (option.deprecated == "true"). A JSON boolean is never
                // equal to the string in JS, so a boolean here would make
                // deprecation silently do nothing in the live editor.
                .put("deprecated", deprecated.toString())
                .put("value", value)
                // The constant's Javadoc comment (one line), read from the
                // annotation-processing Element — reflection on the compiled
                // class cannot see it. MIT's processor leaves this "".
                .put("description", description)
        }
    }

    private lateinit var defaultOption: String

    private lateinit var underlyingType: String

    private val elementType: TypeMirror = if (element is ExecutableElement) {
        element.returnType
    } else {
        element.asType()
    }

    private fun options(): List<JSONObject> {
        val optionListEnumName = cleanTypeName(elementType)
        val optionListEnum: Class<*>
        val toValueMethod: Method
        try {
            optionListEnum = AixfyHelperSingleton.loader.loadClass(optionListEnumName)
        } catch (e: ClassNotFoundException) {
            throw IllegalArgumentException(
                "OptionList Class: $optionListEnumName is not available. " +
                "Make sure that it is available to the compiler."
            )
        }
        try {
            toValueMethod = optionListEnum.getDeclaredMethod("toUnderlyingValue")
        } catch (e: NoSuchMethodException) {
            throw IllegalArgumentException(
                "Class: $optionListEnumName must have a toUnderlyingValue() method."
            )
        }

        if (!optionListEnum.isEnum) {
            throw Exception("OptionList is not an enum: $optionListEnumName")
        }

        val enumConsts =
            optionListEnum.enumConstants.associate { Pair(it.toString(), toValueMethod.invoke(it).toString()) }

        // We need the enum elements only for finding which enum const has the Default or Deprecated annotation.
        val enclosedElements = (elementType as DeclaredType).asElement().enclosedElements
        val enumElements = enclosedElements.filter { enumConsts.containsKey(it.simpleName.toString()) }

        // MIT: the default is the first option, or the LAST option tagged
        // with @Default when there is one.
        defaultOption = enumElements.filter { it.getAnnotation(Default::class.java) != null }
            .lastOrNull()?.simpleName?.toString() ?: enumConsts.keys.first()

        // The typeName property returns name like this: com.google.appinventor.components.common.OptionList<java.lang.String>
        // We only need the generic type's name, ie, the part inside <>.
        val optionListInterface = optionListEnum.genericInterfaces.firstOrNull { it.typeName.contains("OptionList") }
        underlyingType = if (optionListInterface != null) {
            optionListInterface.typeName.split("[<>]".toPattern()).getOrNull(1) ?: "java.lang.String"
        } else {
            "java.lang.String"
        }

        val deprecatedMap = enumElements.associate {
            it.simpleName.toString() to (it.getAnnotation(java.lang.Deprecated::class.java) != null || it.getAnnotation(Deprecated::class.java) != null)
        }

        // The Javadoc comment on each enum constant, collapsed to one
        // line. Constants without a comment get "".
        val descriptionMap = enumElements.associate {
            it.simpleName.toString() to (AixfyHelperSingleton.elementUtils
                ?.getDocComment(it)?.replace(Regex("\\s+"), " ")?.trim() ?: "")
        }

        return enumConsts.map {
            Option(
                deprecated = deprecatedMap[it.key] ?: false,
                name = it.key,
                value = it.value,
                description = descriptionMap[it.key] ?: "",
            ).asJsonObject()
        }
    }

    override fun asJsonObject(): JSONObject {
        val enumName = cleanTypeName(elementType).split(".").last()
        return JSONObject()
            .put("className", cleanTypeName(elementType))
            .put("key", enumName)
            .put("tag", enumName)
            .put("options", options())
            .put("underlyingType", underlyingType)
            .put("defaultOpt", defaultOption)
    }
}
