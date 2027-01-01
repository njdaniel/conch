// A button while its own request runs (issue #3777). `disabled` would make the
// browser move the focus to the page's body, so the button stays focusable:
// aria-disabled, which a screen reader reads out, and data-busy for the look
// of a disabled button (app.css). The handler behind it must send nothing
// while busy. A button that is off for any other reason stays `disabled`.
export function busyButton(busy: boolean) {
  return busy ? ({ 'aria-disabled': true, 'aria-busy': true, 'data-busy': true } as const) : {};
}
