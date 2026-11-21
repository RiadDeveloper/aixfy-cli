package com.google.appinventor.components.common

enum class ComponentCategory(val value: String) {
    USERINTERFACE("User Interface"),
    LAYOUT("Layout"),
    MEDIA("Media"),
    ANIMATION("Drawing and Animation"),
    MAPS("Maps"),
    CHARTS("Charts"),
    DATASCIENCE("Data Science"),
    SENSORS("Sensors"),
    SOCIAL("Social"),
    STORAGE("Storage"),
    CONNECTIVITY("Connectivity"),
    LEGOMINDSTORMS("LEGOMINDSTORMS"),
    EXPERIMENTAL("Experimental"),
    EXTENSION("Extension"),
    FUTURE("Future"),
    INTERNAL("For internal use only"),
    UNINITIALIZED("Uninitialized");

    companion object {
        private val DOC_MAP: MutableMap<String, String> = HashMap()

        init {
            DOC_MAP["User Interface"] = "userinterface"
            DOC_MAP["Layout"] = "layout"
            DOC_MAP["Media"] = "media"
            DOC_MAP["Drawing and Animation"] = "animation"
            DOC_MAP["Maps"] = "maps"
            DOC_MAP["Charts"] = "charts"
            DOC_MAP["Data Science"] = "datascience"
            DOC_MAP["Sensors"] = "sensors"
            DOC_MAP["Social"] = "social"
            DOC_MAP["Storage"] = "storage"
            DOC_MAP["Connectivity"] = "connectivity"
            DOC_MAP["LEGOMINDSTORMS"] = "legomindstorms"
            DOC_MAP["Experimental"] = "experimental"
            DOC_MAP["Extension"] = "extension"
            DOC_MAP["Future"] = "future"
        }
    }

    fun getName() = value

    fun getDocName() = DOC_MAP[value]
}
