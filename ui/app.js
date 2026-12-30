/* Opens a window on the DSM desktop and shows index.html in it, as an iframe.
 * Everything the browser window does is in index.html. */
Ext.ns("SYNO.SDS.LonelyStar");

Ext.define("SYNO.SDS.LonelyStar.Instance", {
    extend: "SYNO.SDS.AppInstance",
    appWindowName: "SYNO.SDS.LonelyStar.Window"
});

Ext.define("SYNO.SDS.LonelyStar.Window", {
    extend: "SYNO.SDS.AppWindow",

    constructor: function (config) {
        var me = this, frame;
        me.appInstance = config.appInstance;
        me.callParent([Ext.apply({
            width: 1200, height: 800, minWidth: 480, minHeight: 320,
            resizable: true, maximizable: true, minimizable: true, showHelp: false,
            layout: "fit",
            items: [{
                xtype: "box",
                autoEl: {
                    tag: "iframe", frameborder: "0", style: "width:100%;height:100%;border:0",
                    // DSM sends no cache headers. Load it anew each time, so that an update takes effect.
                    src: "/webman/3rdparty/LonelyStar/index.html?v=" + Date.now()
                },
                listeners: {
                    afterrender: function (box) {
                        frame = box.getEl().dom;
                        frame.addEventListener("load", function () {
                            // DSM does not notice clicks inside the iframe, so raise the window and close open menus.
                            frame.contentWindow.addEventListener("mousedown", function () {
                                me.toFront();
                                Ext.menu.MenuMgr.hideAll();
                            }, true);
                        });
                    }
                }
            }]
        }, config)]);
        // Typing works right after the window was selected by its title bar or in the taskbar.
        me.on("activate", function () {
            setTimeout(function () { if (frame) { frame.contentWindow.focus(); } }, 50);
        });
    }
});
