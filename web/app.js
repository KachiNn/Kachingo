'use strict';
const $ = (id) => document.getElementById(id);
const STATUSES = [['open', '待办'], ['in_progress', '进行中'], ['done', '已完成']];
const PRIORITY = { low: '低', normal: '中', high: '高' };
const state = { user: null, project: null, memberNames: new Map(), ws: null, wsConnecting: false, wsRequest: 0, retry: 0, timer: null, notificationOffset: 0 };

function el(tag, props, ...children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (k === 'class') node.className = v;
    else if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
    else node.setAttribute(k, v);
  }
  for (const c of children) node.append(c);
  return node;
}

function notify(text, isError) {
  const box = $('message');
  box.textContent = text;
  box.className = isError ? 'error' : '';
  box.hidden = !text;
  if (text && !isError) setTimeout(() => { if (box.textContent === text) box.hidden = true; }, 3000);
}

async function api(path, options = {}) {
  const headers = { Accept: 'application/json' };
  const method = options.method || 'GET';
  if (options.body !== undefined) headers['Content-Type'] = 'application/json';
  const user = state.user;
  const csrf = document.cookie.split('; ').find(item => item.startsWith('kachingo_csrf='));
  if (csrf && !['GET', 'HEAD'].includes(method)) headers['X-CSRF-Token'] = csrf.slice('kachingo_csrf='.length);
  const resp = await fetch('/api/v1' + path, { method, headers, credentials: 'same-origin', body: options.body === undefined ? undefined : JSON.stringify(options.body) });
  if (resp.status === 401 && user && state.user === user) { signOut(true); throw new Error('登录已过期，请重新登录'); }
  if (resp.status === 204) return null;
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    const error = new Error(data.error || '请求失败（' + resp.status + '）');
    error.status = resp.status;
    throw error;
  }
  return data;
}

async function guarded(fn) {
  try { await fn(); } catch (err) { notify(err.message, true); }
}

/* ---------- 登录 / 注册 ---------- */
let registerMode = false;
function setMode(register) {
  registerMode = register;
  $('auth-title').textContent = register ? '注册' : '登录';
  $('auth-submit').textContent = register ? '注册并登录' : '登录';
  $('auth-toggle').textContent = register ? '已有账号？登录' : '没有账号？注册';
  $('name-row').hidden = !register;
  $('name').required = register;
  $('password').autocomplete = register ? 'new-password' : 'current-password';
  $('password-hint').hidden = !register;
}

async function authenticate(event) {
  event.preventDefault();
  await guarded(async () => {
    const email = $('email').value.trim();
    const password = $('password').value;
    if (registerMode) {
      const passwordBytes = new TextEncoder().encode(password).length;
      if (passwordBytes < 12 || passwordBytes > 72) {
        throw new Error('注册密码须为 12–72 个 UTF-8 字节');
      }
      await api('/auth/register', { method: 'POST', body: { email, name: $('name').value.trim(), password } });
    }
    const response = await fetch('/api/v1/auth/login', {
      method: 'POST', credentials: 'same-origin',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json', 'X-Kachingo-Auth': 'cookie' },
      body: JSON.stringify({ email, password })
    });
    const login = await response.json().catch(() => ({}));
    if (!response.ok) throw new Error(login.error || '登录失败');
    state.user = login.user;
    $('password').value = '';
    await enterApp();
  });
}

function signOut(expired) {
  closeAssignment();
  if (state.ws) state.ws.close();
  state.ws = null;
  setLive(false);
  state.retry = 0;
  clearTimeout(state.timer);
  state.timer = null;
  state.wsRequest++;
  state.wsConnecting = false;
  if ($("notification-dialog").open) $("notification-dialog").close();
  $("notification-count").hidden = true;
  $("notifications-list").replaceChildren();
  state.notificationOffset = 0;
  state.user = null; state.project = null;
  $('app-view').hidden = true; $('user-box').hidden = true; $('auth-view').hidden = false;
  if (!expired) notify('已退出登录');
}

async function logout() {
  await guarded(async () => {
    await api('/auth/logout', { method: 'POST' });
    signOut(false);
  });
}

async function migrateLegacyBrowserSession() {
  let legacyToken;
  try {
    legacyToken = localStorage.getItem('kachingo_token');
    if (legacyToken) localStorage.removeItem('kachingo_token');
  } catch (_) { return; }
  if (legacyToken) {
    await fetch('/api/v1/auth/cookie-session', {
      method: 'POST', credentials: 'same-origin',
      headers: { Authorization: 'Bearer ' + legacyToken }
    });
  }
}

async function bootstrapSession() {
  await migrateLegacyBrowserSession().catch(() => {});
  try {
    state.user = await api('/me');
    await enterApp();
  } catch (error) {
    if (error.status !== 401) throw error;
  }
}

let notificationRequest = 0;

async function loadNotifications(append = false) {
  if (!state.user) return;
  const user = state.user;
  const request = ++notificationRequest;
  const offset = append ? state.notificationOffset : 0;
  const more = $('notifications-more');
  more.disabled = true;
  let page;
  try {
    page = await api('/notifications?limit=50&offset=' + offset);
  } finally {
    if (notificationRequest === request) more.disabled = false;
  }
  if (state.user !== user || notificationRequest !== request) return;
  const list = $('notifications-list');
  if (!append) {
    list.replaceChildren();
    state.notificationOffset = 0;
  }
  for (const item of page.items) {
    const button = el('button', {
      type: 'button',
      class: item.read_at ? 'notification-item' : 'notification-item unread',
      onclick: () => guarded(() => openNotification(item))
    }, el('span', {}, item.message), el('span', { class: 'meta' }, item.created_at.replace('T', ' ').slice(0, 16)));
    list.append(el('li', {}, button));
  }
  state.notificationOffset += page.items.length;
  const count = $('notification-count');
  count.textContent = page.unread > 99 ? '99+' : String(page.unread);
  count.hidden = page.unread === 0;
  $('notifications-open').setAttribute('aria-label', page.unread ? '通知，' + page.unread + ' 条未读' : '通知');
  $('notifications-empty').hidden = state.notificationOffset > 0;
  more.hidden = state.notificationOffset >= page.total;
  $('notifications-read-all').disabled = page.unread === 0;
}

async function openNotification(item) {
  const user = state.user;
  if (!item.read_at) await api('/notifications/' + item.id, { method: 'PATCH' });
  const projects = await api('/projects');
  if (state.user !== user) return;
  const project = projects.find(candidate => candidate.id === item.project_id);
  $('notification-dialog').close();
  void guarded(loadNotifications);
  if (!project) {
    notify('无法访问该通知所属项目', true);
    return;
  }
  await openProject(project);
  if (item.task_id != null) {
    const card = Array.from(document.querySelectorAll('.task')).find(node => node.dataset.taskId === String(item.task_id));
    if (card) {
      card.setAttribute('tabindex', '-1');
      card.focus({ preventScroll: true });
      card.scrollIntoView({ block: 'center' });
    }
    else notify('任务已删除或不在当前看板页');
  }
}

async function enterApp() {
  if (!state.user) state.user = await api('/me');
  $('user-name').textContent = state.user.name || state.user.email;
  $('auth-view').hidden = true; $('app-view').hidden = false; $('user-box').hidden = false;
  await Promise.all([loadProjects(), loadNotifications()]);
  void guarded(connectLive);
}

/* ---------- 项目 ---------- */
async function loadProjects(selectID) {
  const user = state.user;
  const projects = await api('/projects');
  if (state.user !== user) return;
  const list = $('projects');
  list.replaceChildren();
  if (projects.length === 0) list.append(el('li', {}, '还没有项目，先创建一个'));
  for (const p of projects) {
    const item = el('li', { class: state.project && state.project.id === p.id ? 'active' : '', onclick: () => guarded(() => openProject(p)) }, el('span', {}, p.name), el('span', { class: 'badge' }, p.role));
    list.append(item);
  }
  const target = projects.find((p) => p.id === (selectID || (state.project && state.project.id)));
  if (target) await openProject(target, target.id === state.project?.id);
  else {
    state.project = null;
    $('project-view').hidden = true;
    $('members').replaceChildren();
    $('board').replaceChildren();
  }
}

async function createProject(event) {
  event.preventDefault();
  await guarded(async () => {
    const p = await api('/projects', { method: 'POST', body: { name: $('project-name').value.trim() } });
    $('project-name').value = '';
    await loadProjects(p.id);
  });
}

async function openProject(project, preserveBoardFilter = false) {
  closeAssignment();
  $('members').replaceChildren();
  if (!preserveBoardFilter) {
    resetBoardFilter();
    $('project-stats').replaceChildren();
  }
  state.project = project;
  state.memberNames.clear();
  const assignee = $('task-assignee');
  assignee.replaceChildren(el('option', { value: '' }, '未分配'));
  assignee.disabled = true;
  $('project-view').hidden = false;
  $('project-title').textContent = project.name;
  $('role-badge').textContent = '我的角色：' + project.role;
  const canWrite = project.role !== 'viewer';
  $('task-form').hidden = !canWrite;
  $('member-form').hidden = project.role !== 'owner';
  for (const item of $('projects').children) item.classList.toggle('active', item.firstChild && item.firstChild.textContent === project.name);
  await guarded(loadMembers);
  if (state.project !== project) return;
  await loadBoard();
}

/* ---------- 看板 ---------- */
const boardLimit = 100;
let boardOffsets = [0, 0];
let boardRequest = 0;
let draggedTask = null;

function clearTaskDrag() {
  draggedTask = null;
  for (const column of $('board').querySelectorAll('.drop-target')) column.classList.remove('drop-target');
}

function resetBoardFilter() {
  clearTaskDrag();
  $('board-overdue').checked = false;
  boardOffsets = [0, 0];
  $('board').replaceChildren();
}

async function loadBoard() {
  if (!state.project) return;
  const project = state.project;
  const request = ++boardRequest;
  const overdue = $('board-overdue').checked;
  const path = '/projects/' + project.id;
  const offsets = [...boardOffsets];
  const isCurrent = () => state.project === project && request === boardRequest;
  let columns;
  let summary;
  try {
    if (overdue) {
      [columns, summary] = await Promise.all([Promise.all(STATUSES.slice(0, 2).map(async ([status], index) => {
        const pagePath = path + '/tasks?overdue=true&status=' + status + '&limit=' + boardLimit + '&offset=';
        let page = await api(pagePath + offsets[index]);
        if (isCurrent() && offsets[index] > 0 && offsets[index] >= page.total) {
          offsets[index] = Math.floor(Math.max(0, page.total - 1) / boardLimit) * boardLimit;
          page = await api(pagePath + offsets[index]);
        }
        return page;
      })), api(path + '/board?limit=1')]);
    } else {
      columns = await api(path + '/board?limit=' + boardLimit);
      summary = columns;
    }
  } catch (error) {
    if (isCurrent()) throw error;
    return;
  }
  if (!isCurrent()) return;
  boardOffsets = offsets;
  renderProjectStats(summary);
  const board = $('board');
  board.replaceChildren();
  const today = new Date().toISOString().slice(0, 10);
  STATUSES.forEach(([status, label], index) => {
    const col = columns[index] || { items: [], total: 0 };
    const head = el('h3', {}, el('span', {}, label), el('span', { class: 'badge' }, String(col.total)));
    const box = el('div', { class: 'column', 'data-status': status }, head);
    if (project.role !== 'viewer') {
      const canDrop = () => draggedTask?.project === project && draggedTask.task.status !== status;
      box.addEventListener('dragover', event => {
        if (!canDrop()) return;
        event.preventDefault();
        event.dataTransfer.dropEffect = 'move';
        box.classList.add('drop-target');
      });
      box.addEventListener('dragleave', event => {
        if (!(event.relatedTarget instanceof Node) || !box.contains(event.relatedTarget)) box.classList.remove('drop-target');
      });
      box.addEventListener('drop', event => {
        if (!canDrop()) return;
        event.preventDefault();
        const { task } = draggedTask;
        clearTaskDrag();
        void guarded(() => moveTask(task, status, project));
      });
    }
    for (const task of col.items) box.append(renderTask(task, index, today, project));
    if (!col.items.length) box.append(el('p', { class: 'meta' }, overdue ? '暂无逾期任务' : '暂无任务'));
    if (overdue && (col.total > boardLimit || offsets[index] > 0)) {
      const pages = el('div', { class: 'board-pages' });
      const button = (label, offset) => el('button', { class: 'small', type: 'button', onclick: () => guarded(async () => {
        boardOffsets[index] = offset;
        await loadBoard();
      }) }, label);
      if (offsets[index] > 0) pages.append(button('上一页', offsets[index] - boardLimit));
      pages.append(el('span', {}, '第 ' + (offsets[index] / boardLimit + 1) + ' 页'));
      if (offsets[index] + boardLimit < col.total) pages.append(button('下一页', offsets[index] + boardLimit));
      box.append(pages);
    } else if (!overdue && col.total > col.items.length) {
      box.append(el('p', { class: 'meta' }, '仅显示前 ' + col.items.length + ' 条'));
    }
    board.append(box);
  });
}

function renderProjectStats(columns) {
  const counts = columns.map(column => column.total);
  const total = counts.reduce((sum, count) => sum + count, 0);
  const progress = total ? Math.round(counts[2] * 100 / total) : 0;
  const metrics = [['全部任务', total], ...STATUSES.map(([, label], index) => [label, counts[index]]), ['完成率', progress + '%']];
  $('project-stats').replaceChildren(...metrics.map(([label, value]) => el('div', {},
    el('dt', {}, label), el('dd', {}, String(value)))));
}

function renderTask(task, columnIndex, today, project) {
  const canWrite = project.role !== 'viewer';
  const overdue = task.due_date && task.due_date < today && task.status !== 'done';
  const meta = '优先级 ' + (PRIORITY[task.priority] || task.priority) + (task.due_date ? ' · 截止 ' + task.due_date : '') + (overdue ? '（已逾期）' : '');
  const card = el('div', { class: 'task', 'data-task-id': String(task.id) });
  if (canWrite) {
    card.draggable = true;
    card.addEventListener('dragstart', event => {
      if (event.target !== card) return;
      draggedTask = { task, project };
      event.dataTransfer.effectAllowed = 'move';
      event.dataTransfer.setData('text/plain', String(task.id));
    });
    card.addEventListener('dragend', clearTaskDrag);
  }
  const comments = el('div', { class: 'comments', hidden: '' });
  card.append(el('div', { class: 'title', onclick: () => guarded(() => toggleComments(task, comments)) }, task.title), el('div', { class: overdue ? 'meta overdue' : 'meta' }, meta));
  const assignee = task.assignee_id == null ? '未分配' : (state.memberNames.get(task.assignee_id) || '成员 #' + task.assignee_id);
  card.append(el('div', { class: 'meta task-assignee' }, '负责人：' + assignee));
  if (task.description) card.append(el('div', { class: 'meta' }, task.description));
  if (canWrite) {
    const actions = el('div', { class: 'actions' });
    if (columnIndex > 0) actions.append(el('button', { class: 'small', type: 'button', onclick: () => guarded(() => moveTask(task, STATUSES[columnIndex - 1][0], project)) }, '← ' + STATUSES[columnIndex - 1][1]));
    if (columnIndex < 2) actions.append(el('button', { class: 'small', type: 'button', onclick: () => guarded(() => moveTask(task, STATUSES[columnIndex + 1][0], project)) }, STATUSES[columnIndex + 1][1] + ' →'));
    if (state.memberNames.size) {
      actions.append(el('button', { class: 'small', type: 'button', onclick: () => openAssignment(task) }, '更改负责人'));
    }
    actions.append(el('button', { class: 'small', type: 'button', onclick: () => guarded(() => removeTask(task)) }, '删除'));
    card.append(actions);
  }
  const activity = el('details', { class: 'task-activity' }, el('summary', {}, '活动记录'));
  const history = el('ol', { class: 'activity-list' });
  activity.append(history);
  activity.addEventListener('toggle', () => {
    if (activity.open) void guarded(() => loadTaskActivity(project, task, history));
  });
  card.append(activity, comments);
  return card;
}

async function createTask(event) {
  event.preventDefault();
  await guarded(async () => {
    const project = state.project;
    const body = { title: $('task-title').value.trim(), priority: $('task-priority').value };
    const assignee = $('task-assignee');
    if (!assignee.disabled && assignee.value) body.assignee_id = Number(assignee.value);
    if ($('task-due').value) body.due_date = $('task-due').value;
    await api('/projects/' + project.id + '/tasks', { method: 'POST', body });
    if (state.project !== project) return;
    $('task-title').value = '';
    $('task-due').value = '';
    assignee.value = '';
    await loadBoard();
  });
}

let assignmentDraft = null;

function openAssignment(task) {
  assignmentDraft = { project: state.project, task };
  const select = $('assignment-select');
  select.replaceChildren(...Array.from($('task-assignee').options, option => option.cloneNode(true)));
  select.value = String(task.assignee_id ?? '');
  if (select.selectedIndex < 0) select.value = '';
  $('assignment-task').textContent = task.title;
  $('assignment-error').hidden = true;
  $('assignment-save').disabled = false;
  $('assignment-cancel').disabled = false;
  $('assignment-dialog').showModal();
}

function closeAssignment() {
  assignmentDraft = null;
  $('assignment-dialog').close();
}

async function saveAssignment(event) {
  event.preventDefault();
  const draft = assignmentDraft;
  const save = $('assignment-save');
  const cancel = $('assignment-cancel');
  if (!draft || save.disabled) return;
  const { project, task } = draft;
  const value = $('assignment-select').value;
  const assigneeID = value ? Number(value) : null;
  if (assigneeID === task.assignee_id) {
    closeAssignment();
    return;
  }
  const errorBox = $('assignment-error');
  errorBox.hidden = true;
  save.disabled = cancel.disabled = true;
  try {
    await api('/projects/' + project.id + '/tasks/' + task.id, {
      method: 'PATCH', body: { assignee_id: assigneeID, version: task.version }
    });
  } catch (error) {
    if (assignmentDraft !== draft) return;
    if (error.status === 409) {
      closeAssignment();
      await loadBoard();
      notify('任务已被更新，请在看板上重新选择负责人。', true);
      return;
    }
    errorBox.textContent = error.message;
    errorBox.hidden = false;
    save.disabled = cancel.disabled = false;
    return;
  }
  if (assignmentDraft === draft) closeAssignment();
  if (state.project === project) await loadBoard();
}

async function moveTask(task, status, project) {
  if (state.project !== project || project.role === 'viewer' || task.status === status) return;
  try {
    await api('/projects/' + project.id + '/tasks/' + task.id, { method: 'PATCH', body: { status, version: task.version } });
  } catch (err) {
    if (state.project === project && err.status === 409) {
      await loadBoard();
      throw new Error('任务已更新，看板已刷新，请重新移动。');
    }
    throw err;
  }
  if (state.project === project) await loadBoard();
}

async function removeTask(task) {
  if (!window.confirm('确定删除任务“' + task.title + '”？评论也会一并删除。')) return;
  await api('/projects/' + state.project.id + '/tasks/' + task.id, { method: 'DELETE' });
  await loadBoard();
}

async function loadTaskActivity(project, task, history) {
  history.replaceChildren(el('li', {}, '正在加载活动…'));
  try {
    const events = await api('/projects/' + project.id + '/tasks/' + task.id + '/events');
    if (state.project !== project || !history.isConnected) return;
    const labels = Object.fromEntries(STATUSES);
    history.replaceChildren(...events.map(event => {
      const actor = state.memberNames.get(event.actor_id) || (event.actor_id ? '成员 #' + event.actor_id : '已注销用户');
      const action = event.event_type === 'created' ? '创建了任务' :
        event.event_type === 'status_changed' ? '将状态从 ' + (labels[event.from_status] || event.from_status) + ' 改为 ' + (labels[event.to_status] || event.to_status) : '更新了任务';
      const time = new Date(event.created_at);
      const label = Number.isNaN(time.getTime()) ? event.created_at : time.toLocaleString();
      return el('li', {}, el('span', {}, actor + ' ' + action), el('time', { datetime: event.created_at }, label));
    }));
    if (!events.length) history.append(el('li', {}, '暂无已记录的活动'));
  } catch (error) {
    if (state.project !== project || !history.isConnected) return;
    history.replaceChildren(el('li', {}, '无法加载活动记录。请重新展开。'));
    throw error;
  }
}

/* ---------- 评论 ---------- */
async function toggleComments(task, box) {
  if (!box.hidden) { box.hidden = true; return; }
  box.hidden = false;
  await renderComments(task, box);
}

async function renderComments(task, box) {
  const items = await api('/projects/' + state.project.id + '/tasks/' + task.id + '/comments');
  box.replaceChildren();
  if (items.length === 0) box.append(el('p', { class: 'meta' }, '暂无评论'));
  for (const c of items) box.append(el('p', {}, el('strong', {}, (c.author_name || '已注销用户') + '：'), c.body));
  if (state.project.role === 'viewer') return;
  const input = el('input', { type: 'text', placeholder: '写评论…', maxlength: '5000', required: '' });
  const form = el('form', { onsubmit: (event) => { event.preventDefault(); guarded(async () => {
    await api('/projects/' + state.project.id + '/tasks/' + task.id + '/comments', { method: 'POST', body: { body: input.value.trim() } });
    await renderComments(task, box);
  }); } }, input, el('button', { class: 'small', type: 'submit' }, '发送'));
  box.append(form);
}

/* ---------- 成员 ---------- */
async function loadMembers() {
  const project = state.project;
  const membersPath = '/projects/' + project.id + '/members';
  const members = await api(membersPath);
  if (state.project !== project) return;

  state.memberNames = new Map(members.map(({ user }) => [user.id, user.name]));
  const assignee = $('task-assignee');
  const selected = assignee.value;
  assignee.replaceChildren(el('option', { value: '' }, '未分配'));
  for (const { user } of members) {
    assignee.append(el('option', { value: user.id }, user.name + '（' + user.email + '）'));
  }
  assignee.value = state.memberNames.has(Number(selected)) ? selected : '';
  assignee.disabled = project.role === 'viewer';

  const list = $('members');
  list.replaceChildren();
  if (members.length === 0) list.append(el('li', { class: 'meta' }, '暂无成员'));
  for (const member of members) {
    const badge = el('span', { class: 'badge' }, member.role);
    const actions = el('div', { class: 'member-actions' }, badge);
    const name = el('span', { class: 'member-name' }, member.user.name + '（' + member.user.email + '）');
    if (project.role === 'owner' && member.role !== 'owner') {
      const memberPath = membersPath + '/' + member.user.id;
      const change = el('button', { class: 'small', type: 'button' });
      const remove = el('button', { class: 'small', type: 'button' }, '移除');
      const updateLabel = () => {
        const label = member.role === 'viewer' ? '设为编辑' : '设为只读';
        change.textContent = label;
        change.setAttribute('aria-label', '将 ' + member.user.name + ' ' + label);
      };
      updateLabel();
      const runMemberAction = (action) => guarded(async () => {
        if (state.project !== project) return;
        change.disabled = remove.disabled = true;
        try {
          await action();
        } finally {
          change.disabled = remove.disabled = false;
        }
      });
      change.addEventListener('click', () => runMemberAction(async () => {
        const role = member.role === 'viewer' ? 'editor' : 'viewer';
        await api(memberPath, { method: 'PATCH', body: { role } });
        if (state.project !== project) return;
        member.role = role;
        badge.textContent = role;
        updateLabel();
        notify('已更新 ' + member.user.name + ' 的角色');
      }));
      remove.addEventListener('click', () => runMemberAction(async () => {
        if (!window.confirm('移除成员 ' + member.user.name + '？')) return;
        await api(memberPath, { method: 'DELETE' });
        if (state.project !== project) return;
        await loadMembers();
        if (state.project === project) await loadBoard();
      }));
      actions.append(change, remove);
    }
    list.append(el('li', {}, name, actions));
  }
}

async function addMember(event) {
  event.preventDefault();
  await guarded(async () => {
    const project = state.project;
    if (!project) return;
    await api('/projects/' + project.id + '/members', { method: 'POST', body: { email: $('member-email').value.trim(), role: $('member-role').value } });
    if (state.project !== project) return;
    $('member-email').value = '';
    await loadMembers();
    if (state.project === project) notify('已添加成员');
  });
}

/* ---------- 实时刷新 ---------- */
function setLive(on) {
  const badge = $('live');
  badge.textContent = on ? '实时同步中' : '离线';
  badge.classList.toggle('on', on);
}

function scheduleLiveReconnect() {
  if (!state.user || state.timer) return;
  state.retry = Math.min(state.retry + 1, 6);
  state.timer = setTimeout(() => {
    state.timer = null;
    void guarded(connectLive);
  }, 1000 * 2 ** state.retry);
}

async function connectLive() {
  if (state.ws || state.wsConnecting || !state.user) return;
  const request = ++state.wsRequest;
  const user = state.user;
  state.wsConnecting = true;
  try {
    const { ticket } = await api('/auth/ws-ticket', { method: 'POST' });
    if (state.wsRequest !== request || state.user !== user || state.ws) return;
    const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(scheme + '//' + location.host + '/ws?ticket=' + encodeURIComponent(ticket));
    state.ws = ws;
    let pending = 0;
    ws.onopen = () => {
      if (state.ws !== ws) return;
      state.retry = 0;
      setLive(true);
      void guarded(() => Promise.all([loadProjects(), loadNotifications()]));
    };
    ws.onmessage = (event) => {
      if (state.ws !== ws) return;
      let msg;
      try { msg = JSON.parse(event.data); } catch (_) { return; }
      if (msg.type === 'notification_created') {
        void guarded(() => loadNotifications());
        return;
      }
      if (!state.project || msg.project_id !== state.project.id) return;
      if (msg.type === 'comment_created') {
        const taskID = msg.data && Number.isSafeInteger(msg.data.task_id) ? msg.data.task_id : 0;
        const project = state.project;
        const card = taskID ? document.querySelector('.task[data-task-id="' + taskID + '"]') : null;
        const box = card && card.querySelector('.comments');
        if (box && !box.hidden) {
          void guarded(async () => {
            const task = await api('/projects/' + project.id + '/tasks/' + taskID);
            if (state.project === project && box.isConnected && !box.hidden) await renderComments(task, box);
          });
        }
        return;
      }
      clearTimeout(pending);
      pending = setTimeout(() => guarded(loadBoard), 200);
    };
    ws.onclose = () => {
      clearTimeout(pending);
      if (state.ws !== ws) return;
      state.ws = null;
      setLive(false);
      scheduleLiveReconnect();
    };
  } catch (error) {
    if (state.wsRequest === request && state.user === user) scheduleLiveReconnect();
    throw error;
  } finally {
    if (state.wsRequest === request) state.wsConnecting = false;
  }
}

/* ---------- 启动 ---------- */
$('auth-form').addEventListener('submit', authenticate);
$('auth-toggle').addEventListener('click', () => setMode(!registerMode));
$('logout').addEventListener('click', logout);
$('notifications-open').addEventListener('click', () => guarded(async () => {
  $('notification-dialog').showModal();
  await loadNotifications();
}));
$('notifications-close').addEventListener('click', () => $('notification-dialog').close());
$('notifications-read-all').addEventListener('click', () => guarded(async () => {
  await api('/notifications/read-all', { method: 'POST' });
  await loadNotifications();
}));
$('notifications-more').addEventListener('click', () => guarded(() => loadNotifications(true)));
$('project-form').addEventListener('submit', createProject);
$('task-form').addEventListener('submit', createTask);
$('board-overdue').addEventListener('change', () => guarded(async () => {
  boardOffsets = [0, 0];
  $('board').replaceChildren();
  await loadBoard();
}));
$('assignment-form').addEventListener('submit', event => guarded(() => saveAssignment(event)));
$('assignment-cancel').addEventListener('click', closeAssignment);
$('assignment-dialog').addEventListener('cancel', event => {
  event.preventDefault();
  if (!$('assignment-save').disabled) closeAssignment();
});
$('member-form').addEventListener('submit', addMember);
void guarded(bootstrapSession);
