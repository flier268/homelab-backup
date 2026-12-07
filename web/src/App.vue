<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import DashboardView from './components/dashboard/DashboardView.vue'
import EditorView from './components/editor/EditorView.vue'
import GuideView from './components/guide/GuideView.vue'
import LoginView from './components/login/LoginView.vue'
import SessionWarningDialog from './components/session/SessionWarningDialog.vue'
import SnapshotsView from './components/snapshots/SnapshotsView.vue'
import RestoresView from './components/restores/RestoresView.vue'
import AuditView from './components/audit/AuditView.vue'
import TaskDetailView from './components/tasks/TaskDetailView.vue'
import TasksView from './components/tasks/TasksView.vue'
import SchedulesView from './components/schedules/SchedulesView.vue'
import SettingsView from './components/settings/SettingsView.vue'
import SetupWizard from './components/setup/SetupWizard.vue'
import StorageView from './components/storage/StorageView.vue'
import NotificationsView from './components/notifications/NotificationsView.vue'
import { needsSetup } from './composables/useFirstRun'
import {
  useHashNavigation,
  type AppView,
  type EditorSection,
} from './composables/useHashNavigation'
import { useSession } from './composables/useSession'

const { route, navigate } = useHashNavigation()
const session = useSession()
const state = session.state

const signedIn = computed(() => state.status === 'signed-in')
// The editor's draft lives only in this page. It stays mounted (hidden)
// when the session times out, so signing in again keeps unsaved work; an
// explicit sign-out discards it.
const keepEditor = ref(false)
watch(signedIn, (value) => {
  if (value) keepEditor.value = true
})

function logout(): void {
  keepEditor.value = false
  void session.logout()
}

const navItems: { view: AppView; label: string; section?: string }[] = [
  { view: 'dashboard', label: '儀表板' },
  { view: 'snapshots', label: '快照' },
  { view: 'restores', label: '還原' },
  { view: 'tasks', label: '任務' },
  { view: 'schedules', label: '排程' },
  { view: 'storage', label: '儲存' },
  { view: 'notifications', label: '通知' },
  { view: 'editor', label: '設定編輯器', section: 'overview' },
  { view: 'settings', label: '設定' },
  { view: 'guide', label: '指南', section: 'goal' },
]

function openEditor(section: EditorSection): void {
  navigate('editor', section)
}

function updateEditorSection(section: EditorSection): void {
  if (route.value.view === 'editor') navigate('editor', section)
}

watch(
  () => state.status,
  (status) => {
    if (status === 'signed-out' && route.value.view !== 'login') navigate('login')
    if (status === 'signed-in' && route.value.view === 'login') navigate('dashboard')
    if (status === 'signed-in') void openSetupIfNeeded()
  },
)

// A host without config.yaml starts in the first-run wizard.
async function openSetupIfNeeded(): Promise<void> {
  if (route.value.view !== 'dashboard') return
  if (await needsSetup()) navigate('setup')
}

onMounted(() => {
  void session.restore()
})
</script>

<template>
  <div class="app-shell">
    <header class="app-header">
      <div class="brand">
        <img class="brand-mark" src="/favicon.svg" alt="" width="42" height="42" />
        <div>
          <p>homelab-backup</p>
          <h1>備份管理</h1>
        </div>
      </div>
      <nav v-if="signedIn" class="app-view-nav" aria-label="主要功能">
        <button
          v-for="item in navItems"
          :key="item.view"
          type="button"
          :class="{ active: route.view === item.view }"
          @click="navigate(item.view, item.section)"
        >
          {{ item.label }}
        </button>
      </nav>
      <div v-if="signedIn" class="header-actions">
        <span class="muted small">v{{ state.info?.version }}</span>
        <el-button size="small" @click="logout">登出</el-button>
      </div>
    </header>

    <main v-if="state.status === 'unknown'" class="loading-view">
      <p class="muted">載入中…</p>
    </main>

    <LoginView
      v-else-if="!signedIn"
      :notice="state.notice"
      :login="session.login"
      :login-totp="session.loginTOTP"
      :login-passkey="session.loginPasskey"
    />

    <template v-else>
      <DashboardView v-if="route.view === 'dashboard' || route.view === 'login'" />
      <SnapshotsView v-if="route.view === 'snapshots'" />
      <RestoresView v-if="route.view === 'restores'" />
      <TaskDetailView v-if="route.view === 'tasks' && route.section" :id="route.section" />
      <TasksView v-else-if="route.view === 'tasks'" />
      <AuditView v-if="route.view === 'audit'" />
      <SchedulesView v-if="route.view === 'schedules'" />
      <StorageView v-if="route.view === 'storage'" />
      <NotificationsView v-if="route.view === 'notifications'" />
      <SettingsView v-if="route.view === 'settings'" />
      <SetupWizard v-if="route.view === 'setup'" />
      <GuideView
        v-show="route.view === 'guide'"
        :section="route.section"
        @open-editor="openEditor"
      />
    </template>
    <EditorView
      v-if="keepEditor"
      v-show="signedIn && route.view === 'editor'"
      :section="route.view === 'editor' ? route.section : undefined"
      :active="signedIn && route.view === 'editor'"
      @open-guide="navigate('guide', $event)"
      @section-change="updateEditorSection"
    />

    <SessionWarningDialog
      :warning="signedIn ? state.warning : null"
      @extend="session.refresh()"
      @logout="logout"
    />
  </div>
</template>
