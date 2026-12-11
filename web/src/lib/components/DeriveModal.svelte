<script lang="ts">
  import {
    appStore,
    chooseDefaultProfile,
    interpolateContextPrompt,
  } from '../stores/app.svelte';
  import type { TreeNode } from '../types';

  let { parent }: { parent: TreeNode | null } = $props();

  let project = $state('');
  let cwd = $state('');
  let agentType = $state('agy');
  let profileId = $state('agy');
  let launchMode = $state<'direct' | 'shell'>('direct');
  let name = $state('');
  let injectContext = $state(false);
  let contextPrompt = $state('');
  let initialTask = $state('');
  let submitting = $state(false);
  let errorText = $state('');

  $effect(() => {
    const p = parent;
    const prefs = appStore.preferences;
    project = p?.project ?? '';
    cwd = p?.cwd ?? '';
    agentType = p?.agent_type === 'claude' ? 'claude' : 'agy';
    profileId = chooseDefaultProfile(p, prefs, appStore.profiles);
    launchMode = prefs.launch_mode || 'direct';
    name = '';
    const hasParentAV = Boolean(p?.av_session_id);
    injectContext = hasParentAV && Boolean(prefs.inject_parent_context);
    contextPrompt = hasParentAV
      ? interpolateContextPrompt(prefs.context_prompt_template || '', p)
      : '';
    initialTask = '';
    errorText = '';
  });

  function handleProjectChange(nextProj: string): void {
    project = nextProj;
    if (!parent && !cwd) {
      const found = appStore.configuredProjects.find((p) => p.name === nextProj);
      if (found?.path) {
        cwd = found.path;
      }
    }
  }

  async function handleSubmit(e: Event): Promise<void> {
    e.preventDefault();
    submitting = true;
    errorText = '';
    try {
      await appStore.submitDerive({
        parent,
        project,
        cwd,
        agentType,
        profileId,
        launchMode,
        name,
        injectContext,
        contextPrompt,
        initialTask,
      });
    } catch (err) {
      errorText = err instanceof Error ? err.message : '创建会话失败';
    } finally {
      submitting = false;
    }
  }
</script>

<div class="modal-backdrop" onclick={() => appStore.closeDeriveModal()} role="presentation">
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div
    class="modal-card"
    onclick={(e) => e.stopPropagation()}
    role="dialog"
    aria-modal="true"
    aria-labelledby="derive-modal-title"
    tabindex="-1"
  >
    <form class="modal-form" onsubmit={handleSubmit}>
    <div class="modal-header">
      <h3 id="derive-modal-title">
        {parent ? '续接 / 分叉子会话' : '新建根会话'}
      </h3>
      <button type="button" class="close-btn" onclick={() => appStore.closeDeriveModal()}>
        ✕
      </button>
    </div>

    {#if parent}
      <div class="parent-summary">
        <span class="label">父节点:</span>
        <strong>{parent.title || parent.tmux_session_name || parent.node_key}</strong>
        {#if parent.av_session_id}
          <code>{parent.av_session_id}</code>
        {:else}
          <span class="warn-hint">(无 AV 会话 ID，将创建独立 tmux 会话)</span>
        {/if}
      </div>
    {/if}

    <div class="form-grid">
      <div class="field">
        <label for="derive-project">项目归属 (@cc_project)</label>
        <input
          id="derive-project"
          list="agentmux-project-list"
          value={project}
          oninput={(e) => handleProjectChange((e.target as HTMLInputElement).value)}
          placeholder="可选，例如 agentmux"
        />
        <datalist id="agentmux-project-list">
          {#each appStore.allProjects as proj (proj)}
            <option value={proj}></option>
          {/each}
        </datalist>
      </div>

      <div class="field">
        <label for="derive-name">自定义 tmux 会话名 (可选)</label>
        <input
          id="derive-name"
          bind:value={name}
          placeholder="留空则按项目规则自动命名"
        />
      </div>
    </div>

    <div class="field">
      <label for="derive-cwd">工作目录 (CWD)</label>
      <input
        id="derive-cwd"
        bind:value={cwd}
        placeholder="默认继承父目录或当前 HOME"
      />
    </div>

    <div class="form-grid">
      <div class="field">
        <label for="derive-profile">Agent / Profile</label>
        <select
          id="derive-profile"
          value={agentType === 'agy' ? profileId : agentType}
          onchange={(e) => {
            const val = (e.target as HTMLSelectElement).value;
            if (val === 'claude' || val === 'shell') {
              agentType = val;
            } else {
              agentType = 'agy';
              profileId = val;
            }
          }}
        >
          {#each appStore.profiles as prof (prof.id)}
            <option value={prof.id}>{prof.label} (AGY)</option>
          {/each}
          <option value="claude">claude</option>
          <option value="shell">仅 Shell</option>
        </select>
      </div>

      <div class="field">
        <span class="field-title">启动模式</span>
        <div class="mode-toggle">
          <button
            type="button"
            class="mode-btn"
            class:active={launchMode === 'direct'}
            onclick={() => (launchMode = 'direct')}
          >
            直启 Agent
          </button>
          <button
            type="button"
            class="mode-btn"
            class:active={launchMode === 'shell'}
            onclick={() => (launchMode = 'shell')}
          >
            Shell 先行
          </button>
        </div>
      </div>
    </div>

    {#if parent?.av_session_id}
      <div class="context-box">
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={injectContext} />
          <span>携带父会话上下文参考</span>
        </label>
        {#if injectContext}
          <input
            class="context-input"
            bind:value={contextPrompt}
            placeholder="前序会话参考提示词..."
          />
        {/if}
      </div>
    {/if}

    <div class="field">
      <label for="derive-task">首句任务 (可选；留空则仅预填提示词等待确认)</label>
      <textarea
        id="derive-task"
        rows="3"
        bind:value={initialTask}
        placeholder="输入要让子会话立即开始执行的任务..."
      ></textarea>
    </div>

    {#if errorText}
      <div class="error-box" role="alert">{errorText}</div>
    {/if}

    <div class="modal-footer">
      <button type="button" class="btn" onclick={() => appStore.closeDeriveModal()}>
        取消
      </button>
      <button type="submit" class="btn primary" disabled={submitting}>
        {submitting ? '正在创建...' : '创建并进入终端'}
      </button>
    </div>
    </form>
  </div>
</div>

<style>
  .modal-backdrop {
    position: fixed;
    inset: 0;
    z-index: 200;
    background: rgba(9, 13, 20, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 16px;
  }

  .modal-card {
    width: 100%;
    max-width: 540px;
    background: var(--bg-panel);
    border: 1px solid var(--border-color);
    border-radius: 12px;
    padding: 20px;
    box-shadow: 0 20px 50px rgba(0, 0, 0, 0.45);
  }

  .modal-form {
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
  }

  .modal-header h3 {
    margin: 0;
    font-size: 16px;
    color: var(--text-primary);
  }

  .close-btn {
    border: none;
    background: transparent;
    color: var(--text-muted);
    font-size: 16px;
    cursor: pointer;
  }

  .parent-summary {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px;
    font-size: 12px;
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
    border-radius: 8px;
    padding: 8px 10px;
    color: var(--text-secondary);
  }

  .parent-summary code {
    font-size: 11px;
    color: var(--accent);
  }

  .warn-hint {
    color: var(--text-muted);
  }

  .form-grid {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field label,
  .field-title {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .field input,
  .field select,
  .field textarea,
  .context-input {
    width: 100%;
    box-sizing: border-box;
    padding: 8px 10px;
    border-radius: 7px;
    border: 1px solid var(--border-color);
    background: var(--bg-input);
    color: var(--text-primary);
    font-size: 13px;
    font-family: inherit;
  }

  .mode-toggle {
    display: grid;
    grid-template-columns: 1fr 1fr;
    border: 1px solid var(--border-color);
    border-radius: 7px;
    overflow: hidden;
  }

  .mode-btn {
    border: none;
    background: var(--bg-input);
    color: var(--text-secondary);
    padding: 8px;
    font-size: 12.5px;
    cursor: pointer;
  }

  .mode-btn.active {
    background: var(--accent);
    color: #fff;
    font-weight: 600;
  }

  .context-box {
    display: flex;
    flex-direction: column;
    gap: 8px;
    background: var(--bg-sidebar);
    border: 1px solid var(--border-color);
    border-radius: 8px;
    padding: 10px;
  }

  .checkbox-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 12.5px;
    color: var(--text-primary);
    cursor: pointer;
  }

  .error-box {
    font-size: 12px;
    color: #ff7b72;
    background: rgba(248, 81, 73, 0.12);
    border: 1px solid rgba(248, 81, 73, 0.35);
    border-radius: 6px;
    padding: 8px 10px;
  }

  .modal-footer {
    display: flex;
    justify-content: flex-end;
    gap: 8px;
    margin-top: 4px;
  }

  .btn {
    border: 1px solid var(--border-color);
    background: var(--bg-chip);
    color: var(--text-primary);
    border-radius: 7px;
    padding: 8px 14px;
    font-size: 13px;
    cursor: pointer;
  }

  .btn.primary {
    background: var(--accent);
    border-color: var(--accent);
    color: #fff;
    font-weight: 600;
  }
</style>
