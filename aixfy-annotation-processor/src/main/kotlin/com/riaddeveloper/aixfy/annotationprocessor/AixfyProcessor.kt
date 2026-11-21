package com.riaddeveloper.aixfy.annotationprocessor

import com.google.appinventor.components.annotations.Component
import com.google.appinventor.components.annotations.DesignerComponent
import com.riaddeveloper.aixfy.annotationprocessor.block.DesignerProperty
import com.riaddeveloper.aixfy.annotationprocessor.block.Event
import com.riaddeveloper.aixfy.annotationprocessor.block.Function
import com.riaddeveloper.aixfy.annotationprocessor.block.Property
import com.riaddeveloper.aixfy.annotationprocessor.model.Extension
import com.riaddeveloper.aixfy.annotationprocessor.util.designerComponentInfo
import com.riaddeveloper.aixfy.annotationprocessor.util.designerPropertyInfo
import com.riaddeveloper.aixfy.annotationprocessor.util.reportDuplicateAnnotations
import com.riaddeveloper.aixfy.annotationprocessor.util.simpleEventInfo
import com.riaddeveloper.aixfy.annotationprocessor.util.simpleFunctionInfo
import com.riaddeveloper.aixfy.annotationprocessor.util.simplePropertyInfo
import javax.annotation.processing.*
import javax.lang.model.SourceVersion
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.Modifier
import javax.lang.model.element.TypeElement
import javax.lang.model.type.TypeMirror
import javax.lang.model.util.Elements
import javax.lang.model.util.Types
import javax.tools.Diagnostic

@SupportedSourceVersion(SourceVersion.RELEASE_8)
// The @Uses* set mirrors MIT's ComponentProcessor
// SUPPORTED_ANNOTATION_TYPES — except MIT's list names the
// nonexistent singular "UsesFeature" and omits UsesFeatures,
// UsesApplicationMetadata and UsesActivityMetadata. Aixfy lists
// the real annotation names only; the bogus entry is not copied.
@SupportedAnnotationTypes(
    "com.google.appinventor.components.annotations.DesignerComponent",
    "com.google.appinventor.components.annotations.Component",
    "com.google.appinventor.components.annotations.SimpleEvent",
    "com.google.appinventor.components.annotations.Event",
    "com.google.appinventor.components.annotations.SimpleFunction",
    "com.google.appinventor.components.annotations.Function",
    "com.google.appinventor.components.annotations.SimpleProperty",
    "com.google.appinventor.components.annotations.Property",
    "com.google.appinventor.components.annotations.DesignerProperty",
    "com.google.appinventor.components.annotations.Designer",
    "com.google.appinventor.components.annotations.Asset",
    "com.google.appinventor.components.annotations.Options",
    "com.google.appinventor.components.annotations.UsesNativeLibraries",
    "com.google.appinventor.components.annotations.UsesPermissions",
    "com.google.appinventor.components.annotations.UsesLibraries",
    "com.google.appinventor.components.annotations.UsesAssets",
    "com.google.appinventor.components.annotations.UsesActivities",
    "com.google.appinventor.components.annotations.UsesApplicationMetadata",
    "com.google.appinventor.components.annotations.UsesActivityMetadata",
    "com.google.appinventor.components.annotations.UsesBroadcastReceivers",
    "com.google.appinventor.components.annotations.UsesQueries",
    "com.google.appinventor.components.annotations.UsesServices",
    "com.google.appinventor.components.annotations.UsesContentProviders",
    "com.google.appinventor.components.annotations.UsesXmls",
    "com.google.appinventor.components.annotations.UsesFeatures",
    "com.google.appinventor.components.annotations.SimpleBroadcastReceiver",
    "com.google.appinventor.components.common.Default",
)
class AixfyProcessor : AbstractProcessor() {
    private var isFirstRound = true

    private lateinit var messager: Messager
    private lateinit var elementUtils: Elements
    private lateinit var typeUtils: Types

    @Synchronized
    override fun init(processingEnv: ProcessingEnvironment) {
        super.init(processingEnv)
        messager = processingEnv.messager
        elementUtils = processingEnv.elementUtils
        typeUtils = processingEnv.typeUtils
    }

    override fun process(annotations: Set<TypeElement?>, roundEnv: RoundEnvironment): Boolean {
        if (!isFirstRound) {
            return true
        }
        isFirstRound = false

        // A component may be declared with @DesignerComponent or its
        // short alias @Component; both spellings are collected here.
        val elements = (roundEnv.getElementsAnnotatedWith(DesignerComponent::class.java) +
            roundEnv.getElementsAnnotatedWith(Component::class.java))
        val uniqueElements = elements.distinct()

        uniqueElements
            .groupBy { elementUtils.getPackageOf(it).qualifiedName }
            .apply {
                if (this.size > 1) {
                    val classes = this.map {
                        val sb = StringBuilder()
                        it.value.forEach { el ->
                            sb.append("  - ${it.key}.${el.simpleName}\n")
                        }
                        sb.toString()
                    }.joinToString("\n")

                    messager.printMessage(
                        Diagnostic.Kind.ERROR,
                        """
                    |Classes annotated with @DesignerComponent annotation must reside in the same package.
                    |The following classes have different packages:
                    |$classes
                    |NOTE Try moving all the above classes under the same package.
                    """.trimMargin("|")
                    )
                }
            }

        val extensions = try {
            uniqueElements.map {
                processExtensionElement(it, elementUtils)
            }
        } catch (e: Throwable) {
            // A bad block (e.g. an unsupported type on a method) used to
            // kill javac with a bare stack trace. Report it as a compiler
            // error naming the problem instead, and stop without writing
            // half-built metadata files.
            messager.printMessage(Diagnostic.Kind.ERROR, e.message ?: e.toString())
            return false
        }

        generateInfoFiles(extensions)

        return false
    }

    /**
     * Returns the element as an [ExecutableElement], or reports a compiler
     * error and returns null when an annotation was placed on something
     * that is not a method (a field, a class, ...). The old code did an
     * unchecked cast, so misplaced annotations crashed the processor.
     */
    private fun executableOrError(element: Element, annotation: String): ExecutableElement? {
        if (element is ExecutableElement) return element
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "@$annotation must be applied to a method, but \"${element.simpleName}\" is a ${element.kind}."
        )
        return null
    }

    private fun processExtensionElement(element: Element, elementUtils: Elements): Extension {
        // Using both spellings of the same annotation on one element
        // is a build error (see Annotations.kt); check the class and
        // every member before any block is read.
        reportDuplicateAnnotations(element, messager)
        element.enclosedElements.forEach { reportDuplicateAnnotations(it, messager) }

        val events = element.enclosedElements
            .filter {
                it.simpleEventInfo() != null && isPublic(it)
            }
            .mapNotNull { executableOrError(it, "SimpleEvent")?.let { el -> Event(el, messager, elementUtils) } }

        val functions = element.enclosedElements
            .filter {
                it.simpleFunctionInfo() != null && isPublic(it)
            }
            .mapNotNull { executableOrError(it, "SimpleFunction")?.let { el -> Function(el, messager, elementUtils) } }

        val processedProperties = mutableListOf<Property>()
        val rawProperties = element.enclosedElements
            .filter {
                it.simplePropertyInfo() != null && isPublic(it)
            }
            .mapNotNull {
                executableOrError(it, "SimpleProperty")?.let { el ->
                    val property = Property(el, messager, processedProperties, elementUtils)
                    processedProperties.add(property)
                    property
                }
            }
        // MIT emits one blockProperties entry per property name: merge
        // each getter with its setter here, before DesignerProperty is
        // constructed, so its flags (alwaysSend/defaultValue) and its
        // no-category check land on the merged entry, not on the first
        // of two duplicate entries.
        val properties = mergeProperties(rawProperties)
        // The description warning belongs here, after the merge: only
        // now is the merged description final, so a property documented
        // on just one side does not warn spuriously.
        properties.forEach { it.warnIfUndescribed() }

        val designerProperties = element.enclosedElements
            .filter {
                it.designerPropertyInfo() != null &&
                isPublic(it)
            }.mapNotNull { executableOrError(it, "DesignerProperty")?.let { el -> DesignerProperty(el, messager, properties) } }

        val packageName = elementUtils.getPackageOf(element).qualifiedName.toString()
        val className = element.simpleName.toString()
        val fqcn = "$packageName.$className"

        var name = className
        var description = ""
        var helpDescription: String
        var categoryString = "EXTENSION"
        var icon = ""
        var version = 1
        var versionName = ""
        var showOnPalette = true
        var nonVisible = true
        var helpUrl = ""
        var licenseName = ""
        // No local default: the annotation always supplies the value
        // (its own default is now 14, matching MIT), and a local 7
        // here was dead — the annotation assignment below always
        // overwrote it.
        var androidMinSdk: Int

        val designerComp = element.designerComponentInfo()
        if (designerComp != null) {
            name = className
            description = designerComp.description
            // MIT (ComponentProcessor.java): helpString is
            // designerHelpDescription when non-empty, else description.
            helpDescription = designerComp.designerHelpDescription.ifBlank { designerComp.description }
            // MIT: categoryString is category().toString(), never
            // hardcoded — a non-EXTENSION category used to be
            // reported as EXTENSION.
            categoryString = designerComp.category.toString()
            icon = designerComp.iconName
            version = designerComp.version
            versionName = designerComp.versionName
            showOnPalette = designerComp.showOnPalette
            nonVisible = designerComp.nonVisible
            helpUrl = designerComp.helpUrl
            licenseName = designerComp.licenseName
            androidMinSdk = designerComp.androidMinSdk
        } else {
            // Unreachable in practice: processExtensionElement is only
            // called for @DesignerComponent / @Component elements.
            // Fall back to the annotation's own defaults rather than
            // a stale local 7.
            helpDescription = description
            androidMinSdk = 14
        }

        return Extension(
            name,
            description,
            icon,
            fqcn,
            version,
            versionName,
            showOnPalette,
            nonVisible,
            helpUrl,
            licenseName,
            androidMinSdk,
            events,
            functions,
            properties,
            designerProperties,
            nativeLibrariesOf(element),
            usesOf(element),
            helpDescription,
            categoryString
        )
    }

    /**
     * Reads @UsesNativeLibraries off the component class — via
     * annotation *mirrors*, not getAnnotation(), so the read never
     * depends on the annotation class being loadable from the
     * processor's own classpath — and walks the superclass chain,
     * because MIT's ComponentProcessor copies a parent component's
     * native libraries into the child (ComponentProcessor.java
     * ~1680). Each field is comma-split, trimmed, and suffixed
     * exactly the way MIT does it (ComponentProcessor.java
     * 1740–1755): `libraries()` unsuffixed, `v7aLibraries()` +
     * `-v7a`, `v8aLibraries()` + `-v8a`, `x86_64Libraries()` +
     * `-x8a`, the suffix appended after the full `.so` file name.
     * Duplicates collapse (MIT keeps a Set), first-seen order is
     * kept. A superclass that cannot be resolved (a compiled base
     * class the compiler cannot load) simply ends the walk — it
     * cannot carry the annotation for this build.
     */
    private fun nativeLibrariesOf(element: Element): List<String> {
        val out = linkedSetOf<String>()
        var current: Element? = element
        while (current is TypeElement) {
            for (mirror in current.annotationMirrors) {
                val annType = mirror.annotationType.asElement() as? TypeElement ?: continue
                if (annType.qualifiedName.toString() !=
                    "com.google.appinventor.components.annotations.UsesNativeLibraries"
                ) continue
                val values = mirror.elementValues.entries.associate { (method, value) ->
                    method.simpleName.toString() to value.value
                }
                fun addAll(field: String, suffix: String) {
                    val raw = values[field] as? String ?: return
                    raw.split(",").map { it.trim() }
                        .filter { it.isNotEmpty() }
                        .forEach { out.add(it + suffix) }
                }
                addAll("libraries", "")
                addAll("v7aLibraries", "-v7a")
                addAll("v8aLibraries", "-v8a")
                addAll("x86_64Libraries", "-x8a")
            }
            current = try {
                val superMirror: TypeMirror = current.superclass
                (typeUtils.asElement(superMirror) as? TypeElement)
                    ?.takeIf { it.qualifiedName.toString() != "java.lang.Object" }
            } catch (e: Exception) {
                null
            }
        }
        return out.toList()
    }

    /**
     * Reads every @Uses* annotation off the component class (via
     * UsesAnnotationReader.classUses, which walks the superclass
     * chain like MIT) plus the conditional per-block annotations
     * off its public methods. MIT calls
     * processConditionalAnnotations for every public method of a
     * component (properties, events and methods each iterate all
     * of them), so aixfy walks all public enclosed methods here
     * too — not just the ones that became blocks — keyed by the
     * method's simple name, which is the block name MIT keys the
     * "conditionals" object by. A getter and its setter share one
     * block name; their conditionals are unioned (see
     * UsesAnnotationReader.mergeConditional), where MIT would let
     * the second overwrite the first.
     */
    private fun usesOf(element: Element): UsesInfo {
        val reader = UsesAnnotationReader(elementUtils, typeUtils)
        val classUses = if (element is TypeElement) {
            reader.classUses(element)
        } else {
            UsesInfo()
        }
        val conditionals = linkedMapOf<String, ConditionalUses>()
        for (member in element.enclosedElements) {
            if (member !is ExecutableElement) continue
            // Public only, like MIT's isPublicMethod check — but
            // without isPublic()'s warning: a private helper is not
            // a block and must not warn here.
            if (!member.modifiers.contains(Modifier.PUBLIC)) continue
            val conditional = reader.conditionalUses(member) ?: continue
            val blockName = member.simpleName.toString()
            val existing = conditionals[blockName]
            conditionals[blockName] = if (existing == null) {
                conditional
            } else {
                reader.mergeConditional(existing, conditional)
            }
        }
        return classUses.copy(conditionals = conditionals)
    }

    /**
     * Merges @SimpleProperty entries sharing a name (a getter and its
     * setter) into one entry per name, keeping first-seen order. A
     * conflicting non-UNSET category throws, which process() reports
     * as a compiler error.
     */
    private fun mergeProperties(properties: List<Property>): List<Property> {
        val merged = linkedMapOf<String, Property>()
        for (property in properties) {
            val existing = merged[property.name]
            if (existing == null) {
                merged[property.name] = property
            } else {
                existing.mergeWith(property)
            }
        }
        return merged.values.toList()
    }

    private fun generateInfoFiles(extensions: List<Extension>) {
        try {
            // Constructed inside the try: the constructor throws
            // IllegalStateException when AIXFY_PROJECT_ROOT is unset
            // (and createDirectories() can throw IOException), which
            // used to escape process() as a raw stack trace instead of
            // a compiler error.
            val generator = MetadataGenerator(extensions)
            generator.generateComponentsJson()
            generator.generateBuildInfoJson()
        } catch (e: Throwable) {
            messager.printMessage(Diagnostic.Kind.ERROR, e.message ?: e.stackTraceToString())
        }
    }

    private fun isPublic(element: Element): Boolean {
        val isPublic = element.modifiers.contains(Modifier.PUBLIC)
        if (!isPublic) {
            messager.printMessage(
                Diagnostic.Kind.WARNING,
                "Element \"${element.simpleName}\" is private. It should be public to be visible in the blocks editor."
            )
        }
        return isPublic
    }
}
