package com.riaddeveloper.aixfy.annotationprocessor

import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleEvent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.annotations.SimpleProperty
import com.riaddeveloper.aixfy.annotationprocessor.block.DesignerProperty
import com.riaddeveloper.aixfy.annotationprocessor.block.Event
import com.riaddeveloper.aixfy.annotationprocessor.block.Function
import com.riaddeveloper.aixfy.annotationprocessor.block.Property
import com.riaddeveloper.aixfy.annotationprocessor.model.Extension
import javax.annotation.processing.*
import javax.lang.model.SourceVersion
import javax.lang.model.element.Element
import javax.lang.model.element.ExecutableElement
import javax.lang.model.element.Modifier
import javax.lang.model.element.TypeElement
import javax.lang.model.util.Elements
import javax.tools.Diagnostic

@SupportedSourceVersion(SourceVersion.RELEASE_8)
@SupportedAnnotationTypes(
    "com.google.appinventor.components.annotations.DesignerComponent",
    "com.google.appinventor.components.annotations.SimpleEvent",
    "com.google.appinventor.components.annotations.SimpleFunction",
    "com.google.appinventor.components.annotations.SimpleProperty",
    "com.google.appinventor.components.annotations.DesignerProperty",
    "com.google.appinventor.components.annotations.Asset",
    "com.google.appinventor.components.annotations.Options",
    "com.google.appinventor.components.common.Default",
)
class AixfyProcessor : AbstractProcessor() {
    private var isFirstRound = true

    private lateinit var messager: Messager
    private lateinit var elementUtils: Elements

    @Synchronized
    override fun init(processingEnv: ProcessingEnvironment) {
        super.init(processingEnv)
        messager = processingEnv.messager
        elementUtils = processingEnv.elementUtils
    }

    override fun process(annotations: Set<TypeElement?>, roundEnv: RoundEnvironment): Boolean {
        if (!isFirstRound) {
            return true
        }
        isFirstRound = false

        val elements = roundEnv.getElementsAnnotatedWith(DesignerComponent::class.java)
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
        val events = element.enclosedElements
            .filter { 
                it.getAnnotation(SimpleEvent::class.java) != null && isPublic(it) 
            }
            .mapNotNull { executableOrError(it, "SimpleEvent")?.let { el -> Event(el, messager, elementUtils) } }

        val functions = element.enclosedElements
            .filter { 
                it.getAnnotation(SimpleFunction::class.java) != null && isPublic(it) 
            }
            .mapNotNull { executableOrError(it, "SimpleFunction")?.let { el -> Function(el, messager, elementUtils) } }

        val processedProperties = mutableListOf<Property>()
        val rawProperties = element.enclosedElements
            .filter { 
                it.getAnnotation(SimpleProperty::class.java) != null && isPublic(it) 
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
                it.getAnnotation(com.google.appinventor.components.annotations.DesignerProperty::class.java) != null &&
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

        val designerComp = element.getAnnotation(DesignerComponent::class.java)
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
            // called for @DesignerComponent elements. Fall back to the
            // annotation's own defaults rather than a stale local 7.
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
            helpDescription,
            categoryString
        )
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
