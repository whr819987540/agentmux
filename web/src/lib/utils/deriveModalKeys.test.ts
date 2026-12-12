import { describe, expect, it } from 'vitest';
import {
  decideDeriveModalKeyAction,
  type DeriveModalKeyEventLike,
} from './deriveModalKeys';

function makeKeyEvent(
  overrides: Partial<DeriveModalKeyEventLike> = {},
): DeriveModalKeyEventLike {
  return {
    key: 'Enter',
    code: 'Enter',
    altKey: false,
    ctrlKey: false,
    metaKey: false,
    shiftKey: false,
    repeat: false,
    isComposing: false,
    keyCode: 13,
    defaultPrevented: false,
    target: document.body,
    ...overrides,
  };
}

describe('decideDeriveModalKeyAction', () => {
  it('closes the modal on Escape when not composing', () => {
    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ key: 'Escape', keyCode: 27 }), {
        submitting: false,
      }),
    ).toBe('close');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ key: 'Escape', keyCode: 27, isComposing: true }),
        { submitting: false },
      ),
    ).toBe('ignore');
  });

  it('submits on Enter from modal card, body, inputs, select, checkbox, textarea, and submit button', () => {
    const modalCard = document.createElement('div');
    modalCard.className = 'modal-card';
    modalCard.tabIndex = -1;

    const textInput = document.createElement('input');
    textInput.type = 'text';

    const selectEl = document.createElement('select');
    const checkbox = document.createElement('input');
    checkbox.type = 'checkbox';

    const textarea = document.createElement('textarea');

    const submitBtn = document.createElement('button');
    submitBtn.type = 'submit';

    const implicitSubmitBtn = document.createElement('button');

    for (const target of [
      document.body,
      modalCard,
      textInput,
      selectEl,
      checkbox,
      textarea,
      submitBtn,
      implicitSubmitBtn,
    ]) {
      expect(
        decideDeriveModalKeyAction(makeKeyEvent({ target }), { submitting: false }),
      ).toBe('submit');
    }
  });

  it('submits on Enter for already-selected project chips and mode buttons, while letting unselected ones toggle first', () => {
    const selectedChip = document.createElement('button');
    selectedChip.type = 'button';
    selectedChip.className = 'proj-chip selected';
    selectedChip.setAttribute('aria-pressed', 'true');
    const innerSpan = document.createElement('span');
    selectedChip.appendChild(innerSpan);

    const unselectedChip = document.createElement('button');
    unselectedChip.type = 'button';
    unselectedChip.className = 'proj-chip';
    unselectedChip.setAttribute('aria-pressed', 'false');

    const activeModeBtn = document.createElement('button');
    activeModeBtn.type = 'button';
    activeModeBtn.className = 'mode-btn active';
    activeModeBtn.setAttribute('aria-pressed', 'true');

    const inactiveModeBtn = document.createElement('button');
    inactiveModeBtn.type = 'button';
    inactiveModeBtn.className = 'mode-btn';
    inactiveModeBtn.setAttribute('aria-pressed', 'false');

    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: selectedChip }), {
        submitting: false,
      }),
    ).toBe('submit');
    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: innerSpan }), {
        submitting: false,
      }),
    ).toBe('submit');
    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: activeModeBtn }), {
        submitting: false,
      }),
    ).toBe('submit');

    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: unselectedChip }), {
        submitting: false,
      }),
    ).toBe('ignore');
    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: inactiveModeBtn }), {
        submitting: false,
      }),
    ).toBe('ignore');

    // Ctrl+Enter submits even when an unselected option button is focused
    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: unselectedChip, ctrlKey: true }),
        { submitting: false },
      ),
    ).toBe('submit');
  });

  it('preserves native Enter behavior for Cancel, Close, and Browse buttons', () => {
    const cancelBtn = document.createElement('button');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-enter-native', 'true');

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'close-btn';
    closeBtn.setAttribute('data-enter-native', 'true');

    const browseBtn = document.createElement('button');
    browseBtn.type = 'button';
    browseBtn.className = 'browse-btn';

    for (const target of [cancelBtn, closeBtn, browseBtn]) {
      expect(
        decideDeriveModalKeyAction(makeKeyEvent({ target }), { submitting: false }),
      ).toBe('ignore');
    }

    // Cancel/Close stay native even with Ctrl+Enter; Browse allows Ctrl+Enter submit
    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: cancelBtn, ctrlKey: true }),
        { submitting: false },
      ),
    ).toBe('ignore');
    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: browseBtn, ctrlKey: true }),
        { submitting: false },
      ),
    ).toBe('submit');
  });

  it('allows Shift+Enter for newlines in textarea and ignores Alt+Enter and IME composition', () => {
    const textarea = document.createElement('textarea');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, shiftKey: true }),
        { submitting: false },
      ),
    ).toBe('ignore');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, altKey: true }),
        { submitting: false },
      ),
    ).toBe('ignore');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, isComposing: true }),
        { submitting: false },
      ),
    ).toBe('ignore');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, keyCode: 229 }),
        { submitting: false },
      ),
    ).toBe('ignore');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, ctrlKey: true }),
        { submitting: false },
      ),
    ).toBe('submit');

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textarea, metaKey: true }),
        { submitting: false },
      ),
    ).toBe('submit');
  });

  it('does not submit on plain Enter inside the inline directory browser and blocks search-input form submit', () => {
    const dirBrowser = document.createElement('div');
    dirBrowser.className = 'dir-browser';

    const searchInput = document.createElement('input');
    searchInput.type = 'text';
    dirBrowser.appendChild(searchInput);

    const dirRow = document.createElement('div');
    dirRow.className = 'dir-row';
    dirBrowser.appendChild(dirRow);

    const useHereBtn = document.createElement('button');
    useHereBtn.type = 'button';
    dirBrowser.appendChild(useHereBtn);

    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: searchInput }), {
        submitting: false,
      }),
    ).toBe('prevent');

    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: dirRow }), {
        submitting: false,
      }),
    ).toBe('ignore');

    expect(
      decideDeriveModalKeyAction(makeKeyEvent({ target: useHereBtn }), {
        submitting: false,
      }),
    ).toBe('ignore');

    // Ctrl+Enter still submits from directory browser search input
    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: searchInput, ctrlKey: true }),
        { submitting: false },
      ),
    ).toBe('submit');
  });

  it('prevents duplicate submits when already submitting or on key repeat, and respects defaultPrevented', () => {
    const textInput = document.createElement('input');
    const submitBtn = document.createElement('button');
    submitBtn.type = 'submit';
    const selectedChip = document.createElement('button');
    selectedChip.type = 'button';
    selectedChip.setAttribute('aria-pressed', 'true');

    for (const target of [textInput, submitBtn, selectedChip, document.body]) {
      expect(
        decideDeriveModalKeyAction(makeKeyEvent({ target }), { submitting: true }),
      ).toBe('prevent');

      expect(
        decideDeriveModalKeyAction(makeKeyEvent({ target, repeat: true }), {
          submitting: false,
        }),
      ).toBe('prevent');
    }

    expect(
      decideDeriveModalKeyAction(
        makeKeyEvent({ target: textInput, defaultPrevented: true }),
        { submitting: false },
      ),
    ).toBe('ignore');
  });

  it('works end-to-end with real DOM keydown bubbling to window', () => {
    const card = document.createElement('div');
    card.className = 'modal-card';
    card.tabIndex = -1;

    const dirBrowser = document.createElement('div');
    dirBrowser.className = 'dir-browser';
    const dirRow = document.createElement('div');
    dirRow.className = 'dir-row';
    dirRow.tabIndex = 0;
    dirBrowser.appendChild(dirRow);
    card.appendChild(dirBrowser);

    const textarea = document.createElement('textarea');
    card.appendChild(textarea);

    const modeBtn = document.createElement('button');
    modeBtn.type = 'button';
    modeBtn.setAttribute('aria-pressed', 'true');
    card.appendChild(modeBtn);

    const cancelBtn = document.createElement('button');
    cancelBtn.type = 'button';
    cancelBtn.setAttribute('data-enter-native', 'true');
    card.appendChild(cancelBtn);

    document.body.appendChild(card);

    let dirEnters = 0;
    let submits = 0;
    let closes = 0;

    dirRow.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && !e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey) {
        e.preventDefault();
        dirEnters += 1;
      }
    });

    const onWindowKeyDown = (e: KeyboardEvent) => {
      const action = decideDeriveModalKeyAction(e, { submitting: false });
      if (action === 'submit') {
        e.preventDefault();
        submits += 1;
      } else if (action === 'close') {
        e.preventDefault();
        closes += 1;
      } else if (action === 'prevent') {
        e.preventDefault();
      }
    };
    window.addEventListener('keydown', onWindowKeyDown);

    try {
      // Enter on modal card submits
      const cardEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      });
      card.dispatchEvent(cardEnter);
      expect(cardEnter.defaultPrevented).toBe(true);
      expect(submits).toBe(1);

      // Enter on already-active mode button submits
      const modeEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      });
      modeBtn.dispatchEvent(modeEnter);
      expect(modeEnter.defaultPrevented).toBe(true);
      expect(submits).toBe(2);

      // Shift+Enter in textarea does not submit and is not prevented
      const shiftEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        shiftKey: true,
        bubbles: true,
        cancelable: true,
      });
      textarea.dispatchEvent(shiftEnter);
      expect(shiftEnter.defaultPrevented).toBe(false);
      expect(submits).toBe(2);

      // Plain Enter in textarea submits
      const textareaEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      });
      textarea.dispatchEvent(textareaEnter);
      expect(textareaEnter.defaultPrevented).toBe(true);
      expect(submits).toBe(3);

      // Plain Enter on dir-row enters directory without submitting modal
      const dirEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      });
      dirRow.dispatchEvent(dirEnter);
      expect(dirEnters).toBe(1);
      expect(submits).toBe(3);

      // Ctrl+Enter on dir-row submits modal without entering directory
      const dirCtrlEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        ctrlKey: true,
        bubbles: true,
        cancelable: true,
      });
      dirRow.dispatchEvent(dirCtrlEnter);
      expect(dirEnters).toBe(1);
      expect(submits).toBe(4);

      // Enter on cancel button does not submit
      const cancelEnter = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      });
      cancelBtn.dispatchEvent(cancelEnter);
      expect(cancelEnter.defaultPrevented).toBe(false);
      expect(submits).toBe(4);

      // Escape closes modal
      const esc = new KeyboardEvent('keydown', {
        key: 'Escape',
        bubbles: true,
        cancelable: true,
      });
      card.dispatchEvent(esc);
      expect(esc.defaultPrevented).toBe(true);
      expect(closes).toBe(1);
    } finally {
      window.removeEventListener('keydown', onWindowKeyDown);
      card.remove();
    }
  });
});
