export const HOVER_DELAY = {
    tooltip: { open: 350, close: 220 },
    infoTip: { open: 350, close: 220 },   // pointer may travel into the tip during the close grace
    submenu: { open: 100, close: 220, stall: 80 },
} as const;
