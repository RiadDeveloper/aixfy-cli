package com.riaddeveloper.aixfy.annotationprocessor.util

import com.google.appinventor.components.annotations.Component
import com.google.appinventor.components.annotations.Designer
import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.DesignerProperty
import com.google.appinventor.components.annotations.Event
import com.google.appinventor.components.annotations.Function
import com.google.appinventor.components.annotations.Property
import com.google.appinventor.components.annotations.PropertyCategory
import com.google.appinventor.components.annotations.SimpleEvent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.annotations.SimpleProperty
import com.google.appinventor.components.common.ComponentCategory
import javax.annotation.processing.Messager
import javax.lang.model.element.Element
import javax.tools.Diagnostic

// ─── Short annotations ───────────────────────────────────────────────────────
// The short aliases (@Component, @Designer, @Property, @Function, @Event)
// are distinct annotation classes with exactly the same members and
// defaults as their long forms, so `getAnnotation()` can never return
// one when the other was written. These helpers read either form into
// one normalized view, so every consumer below sees the same values
// whichever spelling the extension author used. The long form wins
// when both are present — but that is already a build error, reported
// by reportDuplicateAnnotations(), so the choice never ships.

/** Normalized view of @DesignerComponent / @Component. */
data class ComponentInfo(
    val category: ComponentCategory,
    val description: String,
    val designerHelpDescription: String,
    val showOnPalette: Boolean,
    val nonVisible: Boolean,
    val iconName: String,
    val version: Int,
    val helpUrl: String,
    val androidMinSdk: Int,
    val versionName: String,
    val dateBuilt: String,
    val licenseName: String
)

/** Normalized view of @DesignerProperty / @Designer. */
// NOTE (nb207): MIT's DesignerProperty has no `value` element — the
// old bundled jar carried one, nb207 dropped it — so there is nothing
// to read here. The default comes from `defaultValue` alone.
data class DesignerPropertyInfo(
    val editorType: String,
    val defaultValue: String,
    val alwaysSend: Boolean,
    val editorArgs: Array<String>
)

/** Normalized view of @SimpleProperty / @Property. */
data class SimplePropertyInfo(
    val description: String,
    val category: PropertyCategory,
    val userVisible: Boolean
)

/** Normalized view of @SimpleFunction / @Function and @SimpleEvent / @Event. */
data class SimpleBlockInfo(
    val description: String,
    val userVisible: Boolean
)

fun Element.designerComponentInfo(): ComponentInfo? {
    getAnnotation(DesignerComponent::class.java)?.let {
        return ComponentInfo(
            it.category, it.description, it.designerHelpDescription,
            it.showOnPalette, it.nonVisible, it.iconName, it.version,
            it.helpUrl, it.androidMinSdk, it.versionName, it.dateBuilt,
            it.licenseName
        )
    }
    getAnnotation(Component::class.java)?.let {
        return ComponentInfo(
            it.category, it.description, it.designerHelpDescription,
            it.showOnPalette, it.nonVisible, it.iconName, it.version,
            it.helpUrl, it.androidMinSdk, it.versionName, it.dateBuilt,
            it.licenseName
        )
    }
    return null
}

fun Element.designerPropertyInfo(): DesignerPropertyInfo? {
    getAnnotation(DesignerProperty::class.java)?.let {
        return DesignerPropertyInfo(it.editorType, it.defaultValue, it.alwaysSend, it.editorArgs)
    }
    getAnnotation(Designer::class.java)?.let {
        return DesignerPropertyInfo(it.editorType, it.defaultValue, it.alwaysSend, it.editorArgs)
    }
    return null
}

fun Element.simplePropertyInfo(): SimplePropertyInfo? {
    getAnnotation(SimpleProperty::class.java)?.let {
        return SimplePropertyInfo(it.description, it.category, it.userVisible)
    }
    getAnnotation(Property::class.java)?.let {
        return SimplePropertyInfo(it.description, it.category, it.userVisible)
    }
    return null
}

fun Element.simpleFunctionInfo(): SimpleBlockInfo? {
    getAnnotation(SimpleFunction::class.java)?.let {
        return SimpleBlockInfo(it.description, it.userVisible)
    }
    getAnnotation(Function::class.java)?.let {
        return SimpleBlockInfo(it.description, it.userVisible)
    }
    return null
}

fun Element.simpleEventInfo(): SimpleBlockInfo? {
    getAnnotation(SimpleEvent::class.java)?.let {
        return SimpleBlockInfo(it.description, it.userVisible)
    }
    getAnnotation(Event::class.java)?.let {
        return SimpleBlockInfo(it.description, it.userVisible)
    }
    return null
}

/**
 * Reports a compiler error when [element] carries both the long and
 * the short spelling of the same annotation. The two spellings mean
 * exactly the same thing, so using both is always a mistake, not a
 * combination — the build must fail with a clear message instead of
 * silently picking one.
 */
fun reportDuplicateAnnotations(element: Element, messager: Messager) {
    if (element.getAnnotation(DesignerComponent::class.java) != null &&
        element.getAnnotation(Component::class.java) != null
    ) {
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @DesignerComponent and @Component on \"${element.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (element.getAnnotation(DesignerProperty::class.java) != null &&
        element.getAnnotation(Designer::class.java) != null
    ) {
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @DesignerProperty and @Designer on \"${element.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (element.getAnnotation(SimpleProperty::class.java) != null &&
        element.getAnnotation(Property::class.java) != null
    ) {
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleProperty and @Property on \"${element.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (element.getAnnotation(SimpleFunction::class.java) != null &&
        element.getAnnotation(Function::class.java) != null
    ) {
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleFunction and @Function on \"${element.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (element.getAnnotation(SimpleEvent::class.java) != null &&
        element.getAnnotation(Event::class.java) != null
    ) {
        messager.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleEvent and @Event on \"${element.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
}
