import { afterEach, describe, expect, it } from 'vitest';
import { isEditableElement, shouldAutoFocusTerminal } from './terminalFocus';

describe('terminalFocus (R2-M-10)', () => {
  const created: Element[] = [];
  function el<K extends keyof HTMLElementTagNameMap>(
    tag: K,
    attrs: Record<string, string> = {},
    parent: Element = document.body,
  ): HTMLElementTagNameMap[K] {
    const node = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, v);
    parent.appendChild(node);
    created.push(node);
    return node;
  }

  afterEach(() => {
    for (const node of created.splice(0)) node.remove();
  });

  it('classifies text-entry controls as editable', () => {
    expect(isEditableElement(el('input'))).toBe(true);
    expect(isEditableElement(el('input', { type: 'search' }))).toBe(true);
    expect(isEditableElement(el('input', { type: 'password' }))).toBe(true);
    expect(isEditableElement(el('textarea'))).toBe(true);
    expect(isEditableElement(el('select'))).toBe(true);
    expect(isEditableElement(el('div', { contenteditable: 'true' }))).toBe(true);
    expect(isEditableElement(el('div', { contenteditable: '' }))).toBe(true);

    expect(isEditableElement(el('input', { type: 'checkbox' }))).toBe(false);
    expect(isEditableElement(el('input', { type: 'button' }))).toBe(false);
    expect(isEditableElement(el('button'))).toBe(false);
    expect(isEditableElement(el('div', { tabindex: '0' }))).toBe(false);
    expect(isEditableElement(null)).toBe(false);
  });

  it('never focuses behind a blocking modal', () => {
    const container = el('div');
    for (const explicitIntent of [true, false]) {
      expect(
        shouldAutoFocusTerminal({
          blockingModalOpen: true,
          activeElement: document.body,
          container,
          explicitIntent,
        }),
      ).toBe(false);
    }
  });

  it('focuses when nothing holds focus or focus is already inside the terminal', () => {
    const container = el('div');
    const helper = el('textarea', {}, container);
    for (const activeElement of [null, document.body, document.documentElement, helper]) {
      expect(
        shouldAutoFocusTerminal({
          blockingModalOpen: false,
          activeElement,
          container,
          explicitIntent: false,
        }),
      ).toBe(true);
    }
  });

  it('leaves focus on outside inputs, and on outside controls unless the user just selected the node', () => {
    const container = el('div');
    const search = el('input');
    const row = el('div', { tabindex: '0' });

    // Background reconnect / upload completion
    expect(
      shouldAutoFocusTerminal({ blockingModalOpen: false, activeElement: search, container, explicitIntent: false }),
    ).toBe(false);
    expect(
      shouldAutoFocusTerminal({ blockingModalOpen: false, activeElement: row, container, explicitIntent: false }),
    ).toBe(false);

    // Explicit node selection: the clicked tree row may hand focus to the terminal,
    // but an input the user moved to in the meantime keeps it
    expect(
      shouldAutoFocusTerminal({ blockingModalOpen: false, activeElement: row, container, explicitIntent: true }),
    ).toBe(true);
    expect(
      shouldAutoFocusTerminal({ blockingModalOpen: false, activeElement: search, container, explicitIntent: true }),
    ).toBe(false);
  });

  it('R3-M-12: never on a touch screen (focusing the terminal would pop up the soft keyboard)', () => {
    const container = el('div');
    const row = el('div', { tabindex: '0' });
    for (const activeElement of [document.body, row]) {
      expect(
        shouldAutoFocusTerminal({ blockingModalOpen: false, activeElement, container, explicitIntent: true, touchInput: true }),
      ).toBe(false);
    }
  });
});
