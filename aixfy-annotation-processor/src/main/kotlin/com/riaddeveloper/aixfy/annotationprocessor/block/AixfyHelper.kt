package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.Asset
import com.google.appinventor.components.annotations.Options
import com.google.appinventor.components.common.Default
import shaded.org.json.JSONArray
import shaded.org.json.JSONObject
import java.lang.reflect.Method
import java.net.URLClassLoader
import java.nio.file.Paths
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.TypeElement
import javax.lang.model.type.DeclaredType
import javax.lang.model.type.MirroredTypeException
import javax.lang.model.type.TypeKind
import javax.lang.model.type.TypeMirror

enum class AixfyHelperType {
    OPTION_LIST, ASSET;

    companion object {
        fun tryFrom(element: Element): AixfyHelperType? {
            val type = if (element is ExecutableElement) element.returnType else element.asType()
            return if (element.getAnnotation(Asset::class.java) != null) {
                ASSET
            } else if (element.getAnnotation(Options::class.java) != null) {
                OPTION_LIST
            } else if (type.kind == TypeKind.DECLARED) {
                val el = (type as DeclaredType).asElement() as TypeElement
                val isOptionList = el.interfaces.any {
                    val ty = (it as DeclaredType).asElement() as TypeElement
                    ty.simpleName.toString() == "OptionList"
                }
                if (isOptionList) OPTION_LIST else null
            } else {
                return null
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
        fun tryFrom(element: Element): AixfyHelper? {
            val helperType = AixfyHelperType.tryFrom(element)
            return when (helperType) {
                AixfyHelperType.ASSET -> {
                    val helper = AixfyHelper(
                        type = helperType,
                        data = AssetData(element.getAnnotation(Asset::class.java).value)
                    )
                    helper
                }

                AixfyHelperType.OPTION_LIST -> {
                    val optionsAnnotation = element.getAnnotation(Options::class.java)

                    // effectiveElement is the enum TypeElement used to resolve options.
                    // When @Options is present, the annotated element's own type may be a
                    // primitive wrapper (String, int, etc.). We must use the enum type from
                    // the annotation instead.
                    val effectiveElement: Element
                    val optionListEnumName: String

                    if (optionsAnnotation != null) {
                        var enumElem: Element? = null
                        try {
                            // This will always throw MirroredTypeException at compile time.
                            // For more info: https://stackoverflow.com/a/10167558/12401482
                            optionsAnnotation.value
                        } catch (e: MirroredTypeException) {
                            enumElem = (e.typeMirror as DeclaredType).asElement()
                        }
                        // enumElem is never null here — the annotation always has a value
                        effectiveElement = enumElem!!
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

                    val helper = AixfyHelper(helperType, data)
                    helper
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

private object AixfyHelperSingleton {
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

        // TODO: Should the external dependencies be added as well?

        loader = URLClassLoader(
            arrayOf(
                classesDir.toUri().toURL(),
                annotationsJar.toUri().toURL(),
                runtimeJar.toUri().toURL()
            ),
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
    ) {
        fun asJsonObject(): JSONObject {
            return JSONObject()
                .put("name", name)
                .put("deprecated", deprecated)
                .put("value", value)
                .put("description", "") // Getting enum consts' description doesn't work (also not in AI2's ap)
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
        val optionListEnumName = elementType.toString()
        val optionListEnum: Class<*>
        val toValueMethod: Method
        try {
            optionListEnum = AixfyHelperSingleton.loader.loadClass(optionListEnumName)
            toValueMethod = optionListEnum.getDeclaredMethod("toUnderlyingValue")
        } catch (e: Exception) {
            throw e
        }

        if (!optionListEnum.isEnum) {
            throw Exception("OptionList is not an enum: $optionListEnumName")
        }

        val enumConsts =
            optionListEnum.enumConstants.associate { Pair(it.toString(), toValueMethod.invoke(it).toString()) }

        // We need the enum elements only for finding which enum const has the Default or Deprecated annotation.
        val enclosedElements = (elementType as DeclaredType).asElement().enclosedElements
        val enumElements = enclosedElements.filter { enumConsts.containsKey(it.simpleName.toString()) }

        defaultOption = enumElements.singleOrNull { it.getAnnotation(Default::class.java) != null }
            ?.simpleName?.toString() ?: enumConsts.keys.first()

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

        return enumConsts.map {
            Option(
                deprecated = deprecatedMap[it.key] ?: false,
                name = it.key,
                value = it.value,
            ).asJsonObject()
        }
    }

    override fun asJsonObject(): JSONObject {
        val enumName = elementType.toString().split(".").last()
        return JSONObject()
            .put("className", elementType.toString())
            .put("key", enumName)
            .put("tag", enumName)
            .put("options", options())
            .put("underlyingType", underlyingType)
            .put("defaultOpt", defaultOption)
    }
}
