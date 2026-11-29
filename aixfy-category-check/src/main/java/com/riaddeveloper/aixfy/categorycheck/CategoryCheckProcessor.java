package com.riaddeveloper.aixfy.categorycheck;

import java.util.LinkedHashSet;
import java.util.Map;
import java.util.Set;
import javax.annotation.processing.AbstractProcessor;
import javax.annotation.processing.Messager;
import javax.annotation.processing.RoundEnvironment;
import javax.annotation.processing.SupportedAnnotationTypes;
import javax.annotation.processing.SupportedSourceVersion;
import javax.lang.model.SourceVersion;
import javax.lang.model.element.AnnotationMirror;
import javax.lang.model.element.AnnotationValue;
import javax.lang.model.element.Element;
import javax.lang.model.element.ExecutableElement;
import javax.lang.model.element.TypeElement;
import javax.lang.model.element.VariableElement;
import javax.tools.Diagnostic;

/**
 * Typing-time category check for MIT App Inventor extensions.
 *
 * An extension's category is always EXTENSION. When an author types
 * a wrong category (for example LAYOUT) in @DesignerComponent, this
 * processor reports an error on that exact spot, so the editor
 * underlines it red while typing — the same error the build reports
 * (aixfy-annotation-processor/.../core/Engine.kt), with the same
 * wording, only earlier. An unset category is fine (it defaults to
 * EXTENSION), and EXTENSION is fine.
 *
 * This jar is deliberately UNGATED: it does not call the token gate
 * (docs/jar-security.md §2). Editors run annotation processors
 * themselves — VS Code / Eclipse through the factory path, IntelliJ
 * through its annotation-processing profile — and they cannot mint
 * the per-spawn HMAC token the full processor demands, so a gated
 * jar could never run at typing time. The gate is safe to skip
 * here because this processor can do nothing but report a
 * diagnostic: it writes no files, reads no environment, loads no
 * classes, and only inspects annotation mirrors. The full
 * processor (tools/aixfy-processor.jar) stays token-gated and
 * remains the build-time enforcement.
 *
 * Pure Java, zero dependencies, so it runs on any JDK the tool
 * supports (11+). Diagnostic-only: it never claims the
 * annotations, so it never interferes with the full processor at
 * build time.
 */
@SupportedAnnotationTypes({
    "com.google.appinventor.components.annotations.DesignerComponent",
    "com.google.appinventor.components.annotations.Component"
})
@SupportedSourceVersion(SourceVersion.RELEASE_8)
public class CategoryCheckProcessor extends AbstractProcessor {

    private static final String DESIGNER_COMPONENT =
        "com.google.appinventor.components.annotations.DesignerComponent";
    private static final String COMPONENT =
        "com.google.appinventor.components.annotations.Component";

    @Override
    public boolean process(Set<? extends TypeElement> annotations, RoundEnvironment roundEnv) {
        if (roundEnv.processingOver()) {
            return false;
        }
        // An element annotated with both spellings is visited once:
        // checking it twice would report the same error twice.
        Set<Element> elements = new LinkedHashSet<>();
        for (TypeElement annotation : annotations) {
            elements.addAll(roundEnv.getElementsAnnotatedWith(annotation));
        }
        Messager messager = processingEnv.getMessager();
        for (Element element : elements) {
            checkElement(element, messager);
        }
        // Never claim the annotations: the full processor still
        // needs them at build time.
        return false;
    }

    private void checkElement(Element element, Messager messager) {
        for (AnnotationMirror mirror : element.getAnnotationMirrors()) {
            String annotationName = ((TypeElement) mirror.getAnnotationType().asElement())
                .getQualifiedName().toString();
            if (!DESIGNER_COMPONENT.equals(annotationName)
                    && !COMPONENT.equals(annotationName)) {
                continue;
            }
            AnnotationValue categoryValue = explicitValue(mirror, "category");
            if (categoryValue == null) {
                // Unset: defaults to EXTENSION, no error.
                continue;
            }
            String category = enumConstantName(categoryValue);
            if (category == null
                    || "EXTENSION".equals(category)
                    || "UNINITIALIZED".equals(category)) {
                continue;
            }
            String fqcn = element instanceof TypeElement
                ? ((TypeElement) element).getQualifiedName().toString()
                : element.getSimpleName().toString();
            // Same wording as the build-time error in Engine.kt.
            messager.printMessage(
                Diagnostic.Kind.ERROR,
                "Component " + fqcn + " has category " + category + ", "
                    + "but an extension's category must be ComponentCategory.EXTENSION. "
                    + "Use category = ComponentCategory.EXTENSION (or leave the category unset — it defaults to EXTENSION).",
                element, mirror, categoryValue);
        }
    }

    // explicitValue returns the value the author actually wrote for
    // a member, or null when the member was left out (its default
    // then applies). getElementValues() only carries explicit
    // values, so an absent category is an unset category, not a
    // default — the distinction the rule turns on.
    private static AnnotationValue explicitValue(AnnotationMirror mirror, String member) {
        for (Map.Entry<? extends ExecutableElement, ? extends AnnotationValue> e
                : mirror.getElementValues().entrySet()) {
            if (member.equals(e.getKey().getSimpleName().toString())) {
                return e.getValue();
            }
        }
        return null;
    }

    // enumConstantName returns the simple name of an enum constant
    // value ("LAYOUT"), or null when the value is not an enum
    // constant (a malformed annotation the compiler reports itself).
    private static String enumConstantName(AnnotationValue value) {
        Object v = value.getValue();
        if (v instanceof VariableElement) {
            return ((VariableElement) v).getSimpleName().toString();
        }
        return null;
    }
}
