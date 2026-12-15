// CodeMirror 6 编辑器（按需加载）。内容不受控：父组件经 handle 读取文本，经 onDirty 得知是否有未保存的修改。
import {
  HighlightStyle,
  LanguageDescription,
  syntaxHighlighting,
} from "@codemirror/language";
import { languages } from "@codemirror/language-data";
import { Compartment, EditorState } from "@codemirror/state";
import { EditorView, keymap } from "@codemirror/view";
import { tags as t } from "@lezer/highlight";
import { basicSetup } from "codemirror";
import { type Ref, useEffect, useImperativeHandle, useRef } from "react";

// 只读时也关掉 contenteditable：否则移动端点一下仍会弹出软键盘。
function readOnlyExt(readOnly: boolean) {
  return [EditorState.readOnly.of(readOnly), EditorView.editable.of(!readOnly)];
}

export interface EditorHandle {
  getText(): string;
  focus(): void;
}

// 颜色取自主题变量，跟随亮色 / 暗色。
const theme = EditorView.theme({
  "&": {
    height: "100%",
    color: "var(--foreground)",
    backgroundColor: "transparent",
    fontSize: "13px",
  },
  ".cm-scroller": { fontFamily: "var(--font-mono, ui-monospace, monospace)" },
  ".cm-content": { caretColor: "var(--foreground)" },
  ".cm-cursor, .cm-dropCursor": { borderLeftColor: "var(--foreground)" },
  ".cm-gutters": {
    backgroundColor: "var(--background)",
    color: "var(--muted-foreground)",
    borderRight: "1px solid var(--border)",
  },
  ".cm-activeLine, .cm-activeLineGutter": {
    backgroundColor: "color-mix(in oklab, var(--muted) 60%, transparent)",
  },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, .cm-content ::selection":
    {
      backgroundColor: "color-mix(in oklab, var(--primary) 25%, transparent)",
    },
  ".cm-panels": {
    backgroundColor: "var(--popover)",
    color: "var(--popover-foreground)",
  },
  ".cm-panels.cm-panels-top": { borderBottom: "1px solid var(--border)" },
  ".cm-searchMatch": {
    backgroundColor: "color-mix(in oklab, var(--code-number) 25%, transparent)",
  },
  ".cm-tooltip": {
    backgroundColor: "var(--popover)",
    color: "var(--popover-foreground)",
    border: "1px solid var(--border)",
  },
});

const highlight = HighlightStyle.define([
  {
    tag: [t.keyword, t.operatorKeyword, t.modifier],
    color: "var(--code-keyword)",
  },
  {
    tag: [t.string, t.special(t.string), t.regexp],
    color: "var(--code-string)",
  },
  { tag: [t.number, t.bool, t.null, t.atom], color: "var(--code-number)" },
  {
    tag: [t.function(t.variableName), t.function(t.propertyName)],
    color: "var(--code-function)",
  },
  { tag: [t.typeName, t.className, t.tagName], color: "var(--code-type)" },
  { tag: [t.comment, t.meta], color: "var(--muted-foreground)" },
  { tag: t.heading, fontWeight: "600" },
  { tag: t.strong, fontWeight: "600" },
  { tag: t.emphasis, fontStyle: "italic" },
  { tag: t.link, textDecoration: "underline" },
  { tag: t.invalid, color: "var(--destructive)" },
]);

export default function CodeEditor({
  initial,
  filename,
  readOnly,
  onDirty,
  onSave,
  handle,
}: {
  initial: string;
  filename: string;
  readOnly: boolean;
  onDirty: () => void;
  onSave: () => void;
  handle: Ref<EditorHandle>;
}) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const editable = useRef(new Compartment());
  const language = useRef(new Compartment());
  // 回调经 ref 读取，编辑器只创建一次。
  const callbacks = useRef({ onDirty, onSave });
  useEffect(() => {
    callbacks.current = { onDirty, onSave };
  });

  useImperativeHandle(handle, () => ({
    getText: () => view.current?.state.doc.toString() ?? initial,
    focus: () => view.current?.focus(),
  }));

  // initial、filename 变化时由父组件换 key 重建。
  useEffect(() => {
    const v = new EditorView({
      parent: host.current!,
      state: EditorState.create({
        doc: initial,
        extensions: [
          keymap.of([
            {
              key: "Mod-s",
              preventDefault: true,
              run: () => {
                callbacks.current.onSave();
                return true;
              },
            },
          ]),
          basicSetup,
          theme,
          syntaxHighlighting(highlight),
          EditorView.lineWrapping,
          editable.current.of(readOnlyExt(readOnly)),
          language.current.of([]),
          EditorView.updateListener.of((u) => {
            if (u.docChanged) callbacks.current.onDirty();
          }),
        ],
      }),
    });
    view.current = v;
    let stale = false;
    const desc = LanguageDescription.matchFilename(languages, filename);
    desc?.load().then(
      (support) => {
        if (!stale)
          v.dispatch({ effects: language.current.reconfigure(support) });
      },
      () => {},
    );
    return () => {
      stale = true;
      v.destroy();
      view.current = null;
    };
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, []);

  useEffect(() => {
    view.current?.dispatch({
      effects: editable.current.reconfigure(readOnlyExt(readOnly)),
    });
  }, [readOnly]);

  return <div ref={host} className="h-full min-h-0 overflow-hidden" />;
}
