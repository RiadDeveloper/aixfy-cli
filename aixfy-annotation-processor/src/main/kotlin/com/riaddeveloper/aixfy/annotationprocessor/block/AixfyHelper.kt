package com.riaddeveloper.aixfy.annotationprocessor.block

import com.google.appinventor.components.annotations.Asset
import com.google.appinventor.components.annotations.Options
import com.google.appinventor.components.common.Default
import com.riaddeveloper.aixfy.annotationprocessor.util.binaryName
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

/**
 * MIT's OptionList, the only interface that makes an enum a helper-block
 * dropdown: com.google.appinventor.components.common.OptionList (verified
 * against appinventor-sources). Any other package's OptionList must not
 * count.
 */
private const val OPTION_LIST_QUALIFIED_NAME =
    "com.google.appinventor.components.common.OptionList"

/**
 * The OptionList interface in [el]'s hierarchy, or null. The walk
 * follows super-interfaces recursively, so an enum that implements an
 * intermediate interface (e.g. `interface MyOptions :
 * OptionList<String>`) is found, and the match is on the qualified
 * name, so a different package's OptionList never counts. Null when no
 * super-interface is MIT's OptionList.
 */
private fun findOptionListInterface(
    el: TypeElement,
    visited: MutableSet<String> = mutableSetOf(),
): DeclaredType? {
    val qualifiedName = el.qualifiedName.toString()
    if (!visited.add(qualifiedName)) return null
    for (iface in el.interfaces) {
        val dt = iface as? DeclaredType ?: continue
        val ifaceElement = dt.asElement() as? TypeElement ?: continue
        if (ifaceElement.qualifiedName.toString() == OPTION_LIST_QUALIFIED_NAME) {
            return dt
        }
        findOptionListInterface(ifaceElement, visited)?.let { return it }
    }
    return null
}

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
                if (findOptionListInterface(el) != null) OPTION_LIST else null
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

                    // An enum with no usable options: MIT returns false
                    // from tryAddOptionList and emits no helper at all.
                    if (data.isEmpty()) return null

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

private object AixfyHelperSingleton {
    /**
     * This stores [OptionListData]s of enums that have already been processed.
     */
    val optionListCache = mutableMapOf<String, OptionListData>()

    val loader: ClassLoader

    init {
        // Fail with a clear message when the build did not set the env
        // vars, instead of a NullPointerException from Paths.get(null)
        // at class-init time.
        val projectRoot = System.getenv("AIXFY_PROJECT_ROOT")
            ?: throw IllegalStateException(
                "AIXFY_PROJECT_ROOT environment variable is not set; the build must set it to the " +
                "extension project directory before running the annotation processor."
            )
        val aixfyHome = System.getenv("AIXFY_HOME")
            ?: throw IllegalStateException(
                "AIXFY_HOME environment variable is not set; the build must set it to the Aixfy " +
                "installation directory before running the annotation processor."
            )
        val classesDir = Paths.get(projectRoot, ".AIXFY", "build", "classes")
        // NOTE (2026-11-19): this loader can only load enums whose
        // .class files already exist under classesDir when the
        // processor runs. For Java that holds: javac pre-compiles the
        // sources first. For Kotlin it does NOT: the processor runs
        // inside kapt, before kotlinc has written any classes, so even
        // a top-level Kotlin enum fails here with "OptionList Class:
        // ... is not available" (verified against the pre-fix jar:
        // identical failure for a top-level Kotlin enum, so this is
        // pre-existing, not a nested-enum issue). Fixing that needs a
        // build-flow change — compile Kotlin first, then run the
        // processor over the kapt stubs in a second javac pass — not a
        // loader fix. A Kotlin enum from a dependency jar does work:
        // it is already compiled, and AIXFY_DEPENDENCY_CLASSPATH
        // covers it.
        // The jars live in lib/appinventor/, not libs/: there is no
        // libs/ directory anywhere, and no runtime.jar at all, so the
        // old URLs were dead. annotations.jar is the one that exists;
        // the runtime.jar entry is dropped, not re-pointed — the
        // runtime classes are already visible through the parent
        // classloader (AndroidRuntime.jar is on javac's classpath).
        //
        // The build passes the resolved path as
        // AIXFY_ANNOTATIONS_JAR. AIXFY_HOME is the per-user DATA dir
        // in a non-portable install, so "$AIXFY_HOME/lib/..." does
        // NOT exist there (the tool jars sit at the data dir's top
        // level instead) — the old lookup silently pointed at a
        // missing jar. It was harmless: a URLClassLoader tolerates a
        // missing jar, and every class in annotations.jar is also in
        // aixfy-processor.jar, which the parent classloader already
        // provides (the loader below only ever loads OptionList
        // enums). It is still fixed here, so a future annotations.jar
        // class that is NOT in the processor jar does not break
        // non-portable installs. The fallback keeps old builds
        // working when the env var is unset.
        val annotationsJar = System.getenv("AIXFY_ANNOTATIONS_JAR")
            ?.takeIf { it.isNotBlank() }
            ?.let { Paths.get(it) }
            ?: Paths.get(aixfyHome, "lib", "appinventor", "annotations.jar")

        val urls = mutableListOf(
            classesDir.toUri().toURL(),
            annotationsJar.toUri().toURL()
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
        return cachedOptions
    }

    /**
     * The options, computed once and reused: options() reloads the enum
     * class and re-invokes toUnderlyingValue() on every constant, so
     * calling it from both isEmpty() and asJsonObject() did the whole
     * load twice (and repeated any side effects of a non-pure
     * toUnderlyingValue()).
     */
    private val cachedOptions: List<JSONObject> by lazy { computeOptions() }

    private fun computeOptions(): List<JSONObject> {
        val optionListEnumName = cleanTypeName(elementType)
        // Load by binary name, not by the canonical name above: for a
        // nested enum the canonical name (com.example.Outer.Inner) is
        // not loadable — only com.example.Outer$Inner is. The canonical
        // name is still what the error message and the emitted
        // components.json className carry, exactly as MIT emits them.
        val optionListBinaryName =
            (elementType as? DeclaredType)?.asElement()?.let { binaryName(it as TypeElement) }
                ?: optionListEnumName
        val optionListEnum: Class<*>
        val toValueMethod: Method
        try {
            optionListEnum = AixfyHelperSingleton.loader.loadClass(optionListBinaryName)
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
            // MIT's exact message (ComponentProcessor.java): the old
            // text ("OptionList is not an enum: X", plain Exception)
            // matched nothing MIT emits. Order matches MIT too: the
            // toUnderlyingValue check above runs first, this check
            // second (getEnumConstants() == null in MIT).
            throw IllegalArgumentException(
                "Class: $optionListEnumName should be an enum and declare enum constants."
            )
        }

        // MIT swallows per-constant failures and drops that option; the
        // old code let one throwing toUnderlyingValue() abort the
        // whole build.
        val enumConsts =
            optionListEnum.enumConstants.mapNotNull { const ->
                try {
                    Pair(const.toString(), toValueMethod.invoke(const).toString())
                } catch (_: Exception) {
                    null
                }
            }.toMap()

        // The underlying type is the OptionList interface's type
        // argument, read from the DeclaredType (MIT:
        // getInterfaces().get(0).getTypeArguments().get(0)). The old
        // code string-split the generic type name on [<>], so
        // OptionList<List<String>> came out as "java.util.List".
        // The walk finds OptionList through an intermediate interface
        // too (e.g. `interface MyOptions : OptionList<Integer>` +
        // `enum Foo : MyOptions` reads Integer, not String). A bare
        // type variable (a generic intermediate such as
        // `interface MyOptions<T> : OptionList<T>`) falls back to
        // String, as before — a type variable is never a usable
        // underlying type name.
        underlyingType = run {
            val enumTypeElement = (elementType as? DeclaredType)?.asElement() as? TypeElement
            val optionListInterface = enumTypeElement?.let { findOptionListInterface(it) }
                ?: enumTypeElement?.interfaces?.firstOrNull() as? DeclaredType
            val arg = optionListInterface?.typeArguments?.getOrNull(0)
            if (arg != null && arg.kind != TypeKind.TYPEVAR) arg.toString() else "java.lang.String"
        }

        // An enum with no constants (or none surviving the invoke
        // above): MIT returns false and emits no helper. The old code
        // threw NoSuchElementException at enumConsts.keys.first().
        // defaultOption is lateinit, so set it before returning.
        if (enumConsts.isEmpty()) {
            defaultOption = ""
            return emptyList()
        }

        // We need the enum elements only for finding which enum const has the Default or Deprecated annotation.
        val enclosedElements = (elementType as DeclaredType).asElement().enclosedElements
        val enumElements = enclosedElements.filter { enumConsts.containsKey(it.simpleName.toString()) }

        // MIT: the default is the first option, or the LAST option tagged
        // with @Default when there is one.
        defaultOption = enumElements.filter { it.getAnnotation(Default::class.java) != null }
            .lastOrNull()?.simpleName?.toString() ?: enumConsts.keys.first()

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
        // The emitted className is the canonical (dotted) name, exactly
        // as MIT emits it (ComponentProcessor.tryAddOptionList uses
        // optionElem.asType().toString()), and the block type is the
        // canonical name + "Enum", exactly as MIT's javaTypeToYailType
        // does. The Designer derives the same string from className
        // (blocklyeditor utilities.js: optionListKeyToBlocklyType, and
        // YailTypeToBlocklyType passes any string containing 'Enum'
        // through untouched), so the two agree.
        //
        // KNOWN MIT LIMITATION (not fixable in this tool): for a nested
        // enum the dotted name cannot be used by MIT's toolchain
        // downstream. The Designer generates YAIL
        // `(static-field com.example.Outer.Inner "CONST")` for the
        // dropdown, and Kawa — the compiler MIT uses to build apps —
        // cannot resolve a dotted nested-class name there. Verified
        // against kawa-1.11-modified.jar (2026-11-19): a top-level enum
        // compiles to a direct GETSTATIC, while a nested enum compiles
        // to a dynamic variable lookup that fails at runtime ("unbound
        // location"); the binary name (com.example.Outer$Inner)
        // resolves to a direct static-field access in both the REPL
        // and compiled mode. So a nested enum builds and its dropdown
        // shows in the Designer, but any app that uses the dropdown
        // value fails MIT's app build. Emitting the binary name instead
        // would deviate from MIT's components.json format — className
        // and the block type must change together, since the Designer
        // derives the type from className — and cannot be verified
        // without a live Designer import and a live app build, so this
        // tool keeps MIT's format. Do not "fix" this by emitting '$'
        // names without those two live tests.
        val enumName = cleanTypeName(elementType).split(".").last()
        // MIT (ComponentProcessor.java:2166): the ButtonShape helper's
        // tag is "Shape", not the enum name.
        val tag = if (enumName == "ButtonShape") "Shape" else enumName
        return JSONObject()
            .put("className", cleanTypeName(elementType))
            .put("key", enumName)
            .put("tag", tag)
            .put("options", options())
            .put("underlyingType", underlyingType)
            .put("defaultOpt", defaultOption)
    }

    /**
     * True when the enum declares no usable options (empty enum, or
     * every constant's toUnderlyingValue() failed): MIT emits no helper
     * at all for such an enum.
     */
    fun isEmpty(): Boolean = options().isEmpty()
}
