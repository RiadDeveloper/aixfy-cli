package com.riaddeveloper.aixfy.annotationprocessor.helper

import com.google.appinventor.components.annotations.Asset
import com.google.appinventor.components.annotations.Options
import com.riaddeveloper.aixfy.annotationprocessor.util.ctn
import shaded.org.json.JSONArray
import shaded.org.json.JSONObject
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

enum class HTp {
    OPTION_LIST, ASSET;

    companion object {
        // Annotation mirrors on [e] itself and, for methods, on its
        // return type. @Options and @Asset are TYPE_USE annotations, so
        // when written on a return type (`public @Options(X.class) String
        // foo()`) they live on the return type, not on the method element
        // — plain getAnnotation() never sees them. MIT reads the mirrors
        // the same way (ComponentProcessor.hasOptionListHelper).
        private fun mirrorsOf(e: Element): List<AnnotationMirror> {
            val ms = e.annotationMirrors.toMutableList()
            if (e is ExecutableElement) {
                ms += e.returnType.annotationMirrors
            }
            return ms
        }

        fun findMirror(e: Element, nm: String): AnnotationMirror? =
            mirrorsOf(e).firstOrNull {
                it.annotationType.asElement().simpleName.toString() == nm
            }

        fun tryFrom(e: Element, elements: Elements? = null): HTp? {
            if (e.getAnnotation(Asset::class.java) != null || findMirror(e, "Asset") != null) {
                return ASSET
            }
            if (e.getAnnotation(Options::class.java) != null || findMirror(e, "Options") != null) {
                return OPTION_LIST
            }
            val t = if (e is ExecutableElement) e.returnType else e.asType()
            if (t.kind == TypeKind.DECLARED) {
                val el = (t as DeclaredType).asElement() as TypeElement
                if (olIf(el) != null) return OPTION_LIST
            }
            // K05 residual fallback: a getter-only Kotlin method whose
            // @Options lives only on the return type has no mirror at
            // all (kapt drops it from the stub), but kotlinc records it
            // in the compiled class's kotlin.Metadata — recover the
            // enum from there (KotlinMetadata.kt).
            if (e is ExecutableElement && optionsEnumElement(e, elements) != null) {
                return OPTION_LIST
            }
            return null
        }

        // The @Options enum element for a getter-only Kotlin method
        // whose annotation kapt dropped from the stub, recovered from
        // the compiled class's kotlin.Metadata (KotlinMetadata.kt).
        // Null when there is no such annotation, no Elements to
        // resolve with, or the enum cannot be resolved — callers then
        // behave exactly as before this fix.
        fun optionsEnumElement(e: Element, elements: Elements?): Element? {
            if (elements == null || e !is ExecutableElement) return null
            val bin = KotlinMetadata.optionsEnumBinaryName(e) ?: return null
            return elements.getTypeElement(bin)
        }
    }
}

data class Hlp(
    val type: HTp,
    val data: HDt,
) {
    fun asJsonObject(): JSONObject {
        return JSONObject()
            .put("type", type.toString())
            .put("data", data.asJsonObject())
    }

    companion object {
        // The enum TypeElement named by an @Options annotation on [e]
        // — either a declaration annotation (parameters) or a TYPE_USE
        // annotation on a method's return type. Null when there is none.
        // [elements] feeds the K05 fallback only: a getter-only Kotlin
        // method whose annotation kapt dropped from the stub, recovered
        // from the compiled class's kotlin.Metadata.
        private fun optEnumEl(e: Element, elements: Elements? = null): Element? {
            e.getAnnotation(Options::class.java)?.let {
                try {
                    // This will always throw MirroredTypeException at compile time.
                    // For more info: https://stackoverflow.com/a/10167558/12401482
                    it.value
                } catch (ex: MirroredTypeException) {
                    return (ex.typeMirror as DeclaredType).asElement()
                }
            }
            val m = HTp.findMirror(e, "Options")
            if (m != null) {
                for ((k, v) in m.elementValues) {
                    if (k.simpleName.toString() == "value") {
                        val vv = v.value
                        if (vv is DeclaredType) return vv.asElement()
                    }
                }
            }
            // No mirror at all: K05 residual fallback (see HTp.tryFrom).
            return HTp.optionsEnumElement(e, elements)
        }

        // The extension filter of an @Asset annotation on [e], from a
        // declaration annotation or a return-type TYPE_USE annotation.
        // Empty when there is no annotation or no filter.
        private fun assetFilter(e: Element): Array<String> {
            e.getAnnotation(Asset::class.java)?.let { return it.value }
            val m = HTp.findMirror(e, "Asset") ?: return arrayOf()
            for ((k, v) in m.elementValues) {
                if (k.simpleName.toString() == "value") {
                    val list = v.value as? List<*> ?: return arrayOf()
                    return list.map { (it as AnnotationValue).value.toString() }.toTypedArray()
                }
            }
            return arrayOf()
        }

        fun tryFrom(e: Element, elements: Elements? = null): Hlp? {
            val ht = HTp.tryFrom(e, elements)
            return when (ht) {
                HTp.ASSET -> {
                    Hlp(
                        type = ht,
                        data = ADt(assetFilter(e))
                    )
                }

                HTp.OPTION_LIST -> {
                    // effEl is the enum TypeElement used to resolve options.
                    // When @Options is present, the annotated element's own type may be a
                    // primitive wrapper (String, int, etc.). We must use the enum type from
                    // the annotation instead.
                    val enumEl = optEnumEl(e, elements)
                    val effEl: Element
                    val nm: String

                    if (enumEl != null) {
                        effEl = enumEl
                        nm = effEl.asType().toString()
                    } else if (e is ExecutableElement) {
                        // Native enum return type: the method's return type IS the enum
                        effEl = e
                        nm = e.returnType.toString()
                    } else {
                        // Native enum parameter: the parameter's type IS the enum
                        effEl = e
                        nm = e.asType().toString()
                    }

                    val data = if (Hldr.cache.containsKey(nm)) {
                        Hldr.cache[nm]!!
                    } else {
                        OLd(effEl).apply {
                            Hldr.cache.putIfAbsent(nm, this)
                        }
                    }

                    // An enum with no usable options: MIT returns false
                    // from tryAddOptionList and emits no helper at all.
                    if (data.isEmpty()) return null

                    Hlp(ht, data)
                }

                else -> null
            }
        }
    }
}

abstract class HDt {
    abstract fun asJsonObject(): JSONObject
}

class ADt(private val exts: Array<String> = arrayOf()) : HDt() {
    override fun asJsonObject(): JSONObject {
        return if (exts.isEmpty())
            JSONObject()
        else
            JSONObject().put("filter", JSONArray().apply {
                for (ext in exts) {
                    this.put(ext)
                }
            })
    }
}
