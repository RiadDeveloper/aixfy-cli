package com.riaddeveloper.aixfy.annotationprocessor.util

import javax.lang.model.element.TypeElement
import javax.lang.model.type.ArrayType
import javax.lang.model.type.DeclaredType
import javax.lang.model.type.TypeKind
import javax.lang.model.type.TypeMirror

// MIT's static component-type list (ComponentProcessor.java) — verbatim;
// a missing entry changes a build (the type stops resolving as a component).
private val cmpT = listOf(
    "com.google.appinventor.components.runtime.AccelerometerSensor",
    "com.google.appinventor.components.runtime.ActivityStarter",
    "com.google.appinventor.components.runtime.AndroidNonvisibleComponent",
    "com.google.appinventor.components.runtime.AndroidViewComponent",
    "com.google.appinventor.components.runtime.Ball",
    "com.google.appinventor.components.runtime.BarcodeScanner",
    "com.google.appinventor.components.runtime.Barometer",
    "com.google.appinventor.components.runtime.BluetoothClient",
    "com.google.appinventor.components.runtime.BluetoothConnectionBase",
    "com.google.appinventor.components.runtime.BluetoothServer",
    "com.google.appinventor.components.runtime.BufferedSingleValueSensor",
    "com.google.appinventor.components.runtime.Button",
    "com.google.appinventor.components.runtime.ButtonBase",
    "com.google.appinventor.components.runtime.Camcorder",
    "com.google.appinventor.components.runtime.Camera",
    "com.google.appinventor.components.runtime.Canvas",
    "com.google.appinventor.components.runtime.CheckBox",
    "com.google.appinventor.components.runtime.Circle",
    "com.google.appinventor.components.runtime.Clock",
    "com.google.appinventor.components.runtime.Component",
    "com.google.appinventor.components.runtime.ContactPicker",
    "com.google.appinventor.components.runtime.DatePicker",
    "com.google.appinventor.components.runtime.EmailPicker",
    "com.google.appinventor.components.runtime.Ev3ColorSensor",
    "com.google.appinventor.components.runtime.Ev3Commands",
    "com.google.appinventor.components.runtime.Ev3GyroSensor",
    "com.google.appinventor.components.runtime.Ev3Motors",
    "com.google.appinventor.components.runtime.Ev3Sound",
    "com.google.appinventor.components.runtime.Ev3TouchSensor",
    "com.google.appinventor.components.runtime.Ev3UI",
    "com.google.appinventor.components.runtime.Ev3UltrasonicSensor",
    "com.google.appinventor.components.runtime.FeatureCollection",
    "com.google.appinventor.components.runtime.File",
    "com.google.appinventor.components.runtime.FirebaseDB",
    "com.google.appinventor.components.runtime.Form",
    "com.google.appinventor.components.runtime.FusiontablesControl",
    "com.google.appinventor.components.runtime.GameClient",
    "com.google.appinventor.components.runtime.GyroscopeSensor",
    "com.google.appinventor.components.runtime.HorizontalArrangement",
    "com.google.appinventor.components.runtime.HorizontalScrollArrangement",
    "com.google.appinventor.components.runtime.HVArrangement",
    "com.google.appinventor.components.runtime.Hygrometer",
    "com.google.appinventor.components.runtime.Image",
    "com.google.appinventor.components.runtime.ImagePicker",
    "com.google.appinventor.components.runtime.ImageSprite",
    "com.google.appinventor.components.runtime.Label",
    "com.google.appinventor.components.runtime.LegoMindstormsEv3Base",
    "com.google.appinventor.components.runtime.LegoMindstormsEv3Sensor",
    "com.google.appinventor.components.runtime.LegoMindstormsNxtBase",
    "com.google.appinventor.components.runtime.LegoMindstormsNxtSensor",
    "com.google.appinventor.components.runtime.LightSensor",
    "com.google.appinventor.components.runtime.LinearLayout",
    "com.google.appinventor.components.runtime.LineString",
    "com.google.appinventor.components.runtime.ListPicker",
    "com.google.appinventor.components.runtime.ListView",
    "com.google.appinventor.components.runtime.LocationSensor",
    "com.google.appinventor.components.runtime.MagneticFieldSensor",
    "com.google.appinventor.components.runtime.Map",
    "com.google.appinventor.components.runtime.MapFeatureBase",
    "com.google.appinventor.components.runtime.MapFeatureBaseWithFill",
    "com.google.appinventor.components.runtime.MapFeatureContainerBase",
    "com.google.appinventor.components.runtime.Marker",
    "com.google.appinventor.components.runtime.MediaStore",
    "com.google.appinventor.components.runtime.Navigation",
    "com.google.appinventor.components.runtime.NearField",
    "com.google.appinventor.components.runtime.Notifier",
    "com.google.appinventor.components.runtime.NxtColorSensor",
    "com.google.appinventor.components.runtime.NxtDirectCommands",
    "com.google.appinventor.components.runtime.NxtDrive",
    "com.google.appinventor.components.runtime.NxtLightSensor",
    "com.google.appinventor.components.runtime.NxtSoundSensor",
    "com.google.appinventor.components.runtime.NxtTouchSensor",
    "com.google.appinventor.components.runtime.NxtUltrasonicSensor",
    "com.google.appinventor.components.runtime.OrientationSensor",
    "com.google.appinventor.components.runtime.PasswordTextBox",
    "com.google.appinventor.components.runtime.Pedometer",
    "com.google.appinventor.components.runtime.PhoneCall",
    "com.google.appinventor.components.runtime.PhoneNumberPicker",
    "com.google.appinventor.components.runtime.PhoneStatus",
    "com.google.appinventor.components.runtime.Picker",
    "com.google.appinventor.components.runtime.Player",
    "com.google.appinventor.components.runtime.Polygon",
    "com.google.appinventor.components.runtime.PolygonBase",
    "com.google.appinventor.components.runtime.ProximitySensor",
    "com.google.appinventor.components.runtime.Rectangle",
    "com.google.appinventor.components.runtime.SensorComponent",
    "com.google.appinventor.components.runtime.Serial",
    "com.google.appinventor.components.runtime.Sharing",
    "com.google.appinventor.components.runtime.SingleValueSensor",
    "com.google.appinventor.components.runtime.Slider",
    "com.google.appinventor.components.runtime.Sound",
    "com.google.appinventor.components.runtime.SoundRecorder",
    "com.google.appinventor.components.runtime.SpeechRecognizer",
    "com.google.appinventor.components.runtime.Spinner",
    "com.google.appinventor.components.runtime.Sprite",
    "com.google.appinventor.components.runtime.Switch",
    "com.google.appinventor.components.runtime.TableArrangement",
    "com.google.appinventor.components.runtime.TableLayout",
    "com.google.appinventor.components.runtime.TextBox",
    "com.google.appinventor.components.runtime.TextBoxBase",
    "com.google.appinventor.components.runtime.Texting",
    "com.google.appinventor.components.runtime.TextToSpeech",
    "com.google.appinventor.components.runtime.Thermometer",
    "com.google.appinventor.components.runtime.TimePicker",
    "com.google.appinventor.components.runtime.TinyDB",
    "com.google.appinventor.components.runtime.TinyWebDB",
    "com.google.appinventor.components.runtime.ToggleBase",
    "com.google.appinventor.components.runtime.Twitter",
    "com.google.appinventor.components.runtime.VerticalArrangement",
    "com.google.appinventor.components.runtime.VerticalScrollArrangement",
    "com.google.appinventor.components.runtime.VideoPlayer",
    "com.google.appinventor.components.runtime.VisibleComponent",
    "com.google.appinventor.components.runtime.Voting",
    "com.google.appinventor.components.runtime.Web",
    "com.google.appinventor.components.runtime.WebViewer",
    "com.google.appinventor.components.runtime.YandexTranslate"
)

// The plain qualified name of a type, without any TYPE_USE annotations.
// Java includes annotations in the type string (e.g. a parameter written
// `@Options(X.class) String` has the type `@Options(X.class)
// java.lang.String`), which would poison YAIL conversion and make a
// getter and its setter look like different types. MIT strips them the
// same way in javaTypeToYailType: an annotated declared type becomes its
// qualified name, an annotated primitive its kind.
fun ctn(t: TypeMirror): String {
    if (t.kind == TypeKind.VOID) return "void"
    if (t.annotationMirrors.isEmpty()) return t.toString()
    return when (t) {
        is DeclaredType -> (t.asElement() as TypeElement).qualifiedName.toString()
        is ArrayType -> ctn(t.componentType) + "[]"
        else -> t.kind.toString().lowercase()
    }
}

// The binary name of a (possibly nested) class, e.g.
// `com.example.Outer$Inner` for the canonical `com.example.Outer.Inner`.
// The canonical name is what a TypeMirror prints and what MIT emits as
// the helper's `className` in components.json, but it is NOT a loadable
// class name: ClassLoader.loadClass (and MIT's Class.forName in
// ComponentProcessor.tryAddOptionList) only accept the binary name, so
// a nested enum failed to load with "OptionList Class: ... is not
// available" — in MIT's own processor exactly as in this one.
fun bn(e: TypeElement): String {
    val p = e.enclosingElement
    return if (p is TypeElement) bn(p) + "$" + e.simpleName else e.qualifiedName.toString()
}

private const val CMP_IF = "com.google.appinventor.components.runtime.Component"

// True when [e] is, or extends/implements (directly or transitively),
// `com.google.appinventor.components.runtime.Component`. Mirrors MIT's
// `ComponentProcessor.updateComponentTypes`, which walks the classpath
// and treats any Component subclass as a component type — so
// extension-defined Component subclasses and MIT components missing
// from the static list (AbsoluteArrangement, Chart, CloudDB,
// Spreadsheet, ...) resolve as components instead of failing the build
// with "Can't convert type ... to YAIL type".
private fun isCmp(e: TypeElement, seen: MutableSet<String> = mutableSetOf()): Boolean {
    val q = e.qualifiedName.toString()
    if (q == CMP_IF) return true
    if (!seen.add(q)) return false
    try {
        val s = e.superclass
        if (s.kind != TypeKind.NONE) {
            val se = (s as? DeclaredType)?.asElement() as? TypeElement
            if (se != null && isCmp(se, seen)) return true
        }
    } catch (_: Exception) {
        // The superclass is unavailable (e.g. not on the classpath):
        // fall through to the interfaces, then the static list.
    }
    for (i in e.interfaces) {
        val ie = (i as? DeclaredType)?.asElement() as? TypeElement ?: continue
        try {
            if (isCmp(ie, seen)) return true
        } catch (_: Exception) {
            // Unavailable interface: keep checking the others.
        }
    }
    return false
}

@Throws(IllegalStateException::class)
fun yail(t: TypeMirror, h: Boolean): String {
    val n = ctn(t)
    if (n.startsWith("java.util.List")) return "list"
    if (n.startsWith("com.google.appinventor.components.runtime.util.Continuation")) return "continuation"
    if (n.startsWith("com.google.appinventor.components.runtime.DataSource")) return "component"
    if (cmpT.contains(n)) return "component"
    if (t is DeclaredType) {
        val e = try {
            t.asElement() as? TypeElement
        } catch (_: Exception) {
            null
        }
        if (e != null && isCmp(e)) return "component"
    }
    return yail(n, h)
}

// MIT's boxed-type table (ComponentProcessor.java: BOXED_TYPES) and its
// error text (BOXED_TYPE_ERROR): a boxed primitive is an error unless
// allowBoxed, and MIT only passes allowBoxed=true for Continuation
// underlying types and continuation-method returns — neither of which
// reaches this function. So a boxed type here is always an error,
// including with a helper: MIT checks the boxed table before its enum
// branch, so `@Options(X.class) Integer p` errors in MIT instead of
// emitting an invented "java.lang.IntegerEnum". (MIT's table lists
// "java.lang.Char", a typo that can never match a real type; the real
// class is java.lang.Character, used here.)
private val bxT = mapOf(
    "java.lang.Boolean" to "boolean",
    "java.lang.Byte" to "byte",
    "java.lang.Character" to "char",
    "java.lang.Short" to "short",
    "java.lang.Integer" to "int",
    "java.lang.Long" to "long",
    "java.lang.Float" to "float",
    "java.lang.Double" to "double",
)

@Throws(IllegalStateException::class)
fun yail(n: String, h: Boolean): String {
    if (n.startsWith("java.util.List")) return "list"
    // MIT ComponentProcessor.java: types starting with
    // ...runtime.util.Continuation are "continuation", and types
    // starting with ...runtime.DataSource are "component".
    if (n.startsWith("com.google.appinventor.components.runtime.util.Continuation")) return "continuation"
    if (n.startsWith("com.google.appinventor.components.runtime.DataSource")) return "component"
    if (cmpT.contains(n)) return "component"
    // YailProcedure -> "procedure": MIT's ComponentProcessor has this
    // branch too, but it compares the TypeMirror itself with a String
    // (type.equals("...YailProcedure")), which is always false — dead
    // code in MIT, so MIT's own processor rejects a YailProcedure
    // parameter with "Cannot convert ... to Yail type". The intended
    // YAIL type is "procedure" (Blockly maps it to a YailProcedure
    // socket: YailTypeToBlocklyType("procedure") in utilities.js), so
    // this compares the resolved type string instead and emits it.
    if (n == "com.google.appinventor.components.runtime.util.YailProcedure") return "procedure"
    // Boxed primitives: MIT's error, before the helper fallback below
    // can invent a "<Boxed>Enum" type for them.
    bxT[n]?.let { p ->
        throw Exception("Found use of boxed type $n. Please use the primitive type $p instead")
    }
    return when (n) {
        "boolean" -> "boolean"
        "java.lang.Object" -> "any"
        "java.lang.String" -> "text"
        "java.util.Calendar" -> "InstantInTime"
        "float", "int", "double", "byte", "long", "short" -> "number"
        "com.google.appinventor.components.runtime.util.YailList" -> "list"
        "com.google.appinventor.components.runtime.util.YailObject" -> "yailobject"
        "com.google.appinventor.components.runtime.util.YailDictionary" -> "dictionary"
        else -> if (h) "${n}Enum" else throw Exception("Can't convert type $n to YAIL type")
    }
}
