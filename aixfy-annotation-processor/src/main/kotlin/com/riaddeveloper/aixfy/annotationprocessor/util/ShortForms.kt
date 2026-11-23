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

// The short aliases (@Component, @Designer, @Property, @Function, @Event)
// are distinct annotation classes with exactly the same members and
// defaults as their long forms, so `getAnnotation()` can never return
// one when the other was written. These helpers read either form into
// one normalized view, so every consumer below sees the same values
// whichever spelling the extension author used. The long form wins
// when both are present — but that is already a build error, reported
// by dupChk(), so the choice never ships.

// Normalized view of @DesignerComponent / @Component.
data class CInf(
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

// Normalized view of @DesignerProperty / @Designer.
// NOTE (nb207): MIT's DesignerProperty has no `value` element — the
// old bundled jar carried one, nb207 dropped it — so there is nothing
// to read here. The default comes from `defaultValue` alone.
data class DPInf(
    val editorType: String,
    val defaultValue: String,
    val alwaysSend: Boolean,
    val editorArgs: Array<String>
)

// Normalized view of @SimpleProperty / @Property.
data class SPInf(
    val description: String,
    val category: PropertyCategory,
    val userVisible: Boolean
)

// Normalized view of @SimpleFunction / @Function and @SimpleEvent / @Event.
data class SBInf(
    val description: String,
    val userVisible: Boolean
)

fun Element.dcInf(): CInf? {
    getAnnotation(DesignerComponent::class.java)?.let {
        return CInf(
            it.category, it.description, it.designerHelpDescription,
            it.showOnPalette, it.nonVisible, it.iconName, it.version,
            it.helpUrl, it.androidMinSdk, it.versionName, it.dateBuilt,
            it.licenseName
        )
    }
    getAnnotation(Component::class.java)?.let {
        return CInf(
            it.category, it.description, it.designerHelpDescription,
            it.showOnPalette, it.nonVisible, it.iconName, it.version,
            it.helpUrl, it.androidMinSdk, it.versionName, it.dateBuilt,
            it.licenseName
        )
    }
    return null
}

fun Element.dpInf(): DPInf? {
    getAnnotation(DesignerProperty::class.java)?.let {
        return DPInf(it.editorType, it.defaultValue, it.alwaysSend, it.editorArgs)
    }
    getAnnotation(Designer::class.java)?.let {
        return DPInf(it.editorType, it.defaultValue, it.alwaysSend, it.editorArgs)
    }
    return null
}

fun Element.spInf(): SPInf? {
    getAnnotation(SimpleProperty::class.java)?.let {
        return SPInf(it.description, it.category, it.userVisible)
    }
    getAnnotation(Property::class.java)?.let {
        return SPInf(it.description, it.category, it.userVisible)
    }
    return null
}

fun Element.sfInf(): SBInf? {
    getAnnotation(SimpleFunction::class.java)?.let {
        return SBInf(it.description, it.userVisible)
    }
    getAnnotation(Function::class.java)?.let {
        return SBInf(it.description, it.userVisible)
    }
    return null
}

fun Element.seInf(): SBInf? {
    getAnnotation(SimpleEvent::class.java)?.let {
        return SBInf(it.description, it.userVisible)
    }
    getAnnotation(Event::class.java)?.let {
        return SBInf(it.description, it.userVisible)
    }
    return null
}

// Reports a compiler error when [e] carries both the long and the
// short spelling of the same annotation. The two spellings mean
// exactly the same thing, so using both is always a mistake, not a
// combination — the build must fail with a clear message instead of
// silently picking one.
fun dupChk(e: Element, m: Messager) {
    if (e.getAnnotation(DesignerComponent::class.java) != null &&
        e.getAnnotation(Component::class.java) != null
    ) {
        m.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @DesignerComponent and @Component on \"${e.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (e.getAnnotation(DesignerProperty::class.java) != null &&
        e.getAnnotation(Designer::class.java) != null
    ) {
        m.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @DesignerProperty and @Designer on \"${e.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (e.getAnnotation(SimpleProperty::class.java) != null &&
        e.getAnnotation(Property::class.java) != null
    ) {
        m.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleProperty and @Property on \"${e.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (e.getAnnotation(SimpleFunction::class.java) != null &&
        e.getAnnotation(Function::class.java) != null
    ) {
        m.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleFunction and @Function on \"${e.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
    if (e.getAnnotation(SimpleEvent::class.java) != null &&
        e.getAnnotation(Event::class.java) != null
    ) {
        m.printMessage(
            Diagnostic.Kind.ERROR,
            "Do not use both @SimpleEvent and @Event on \"${e.simpleName}\": " +
                "they are the same annotation — use one."
        )
    }
}
