'use client';

import {
  Alert,
  Badge,
  Box,
  Button,
  Checkbox,
  Code,
  Container,
  Dialog,
  Field,
  Flex,
  Heading,
  HStack,
  Input,
  NativeSelect,
  SimpleGrid,
  Spinner,
  Stat,
  Textarea,
  Table,
  Tabs,
  Text,
} from '@chakra-ui/react';
import { useCallback, useEffect, useState } from 'react';
import type { ReactNode } from 'react';

const API_BASE = (process.env.NEXT_PUBLIC_API_BASE ?? '').replace(/\/$/, '');
const TOKEN_KEY = 'gav.apiToken';

type Image = {
  id: string;
  name: string;
  path: string;
  url: string;
  osId: string;
  arch: string;
  packages: string[];
  installers?: string[];
  preInstallScript?: string;
  setupScript?: string;
};

type Profile = {
  name: string;
  labels: string[];
  imageId: string;
  bridge: string;
  dhcp: boolean;
  ipCidr: string;
  ipRange: string;
  ipGateway: string;
  ipDns: string[];
  vcpus: number;
  memoryMb: number;
  diskGb: number;
  poolSize: number;
};

type QueueEntry = {
  position: number;
  jobId: number;
  runId?: number;
  repo?: string;
  labels: string[];
  waitingSeconds: number;
};

type Overview = {
  version: string;
  uptimeSeconds: number;
  poolSize: number;
  instances: number;
  queued: number;
  queue: QueueEntry[];
  mode: string;
  maxVms: number;
  dhcp: boolean;
  webhookConfigured: boolean;
  catalogFile: string;
  images: Image[];
  profiles: Profile[];
  network: { mode: string; bridge: string; network: string };
  ip: { cidr: string; range: string; gateway: string; dns: string[]; macPrefix: string; usable: number };
  os: { id: string; arch: string; baseImage: string; memoryMb: number; vcpus: number; diskGb: number };
  gitea: {
    configured: boolean;
    url: string;
    labels: string[];
    runnerVersion: string;
    ephemeral: boolean;
    sudo: boolean;
    jobScript: boolean;
    webhookConfigured: boolean;
    webhookUrl: string;
  };
  storage: { pool: string; dir: string };
  controller: { reconcileInterval: string; maxLifetime: string; shutdownGrace: string };
};

type VmInstance = {
  name: string;
  state: string;
  ip: string;
  mac: string;
  prefixLen: number;
  gateway: string;
  osId: string;
  bridge: string;
  network: string;
  dhcp: boolean;
  jobId: number;
  runId: number;
  repo: string;
  imageId: string;
  profile: string;
  labels: string[];
  vcpus: number;
  memoryMb: number;
  diskGb: number;
  storagePool: string;
  rootVolume: string;
  seedVolume: string;
  createdAt: string;
  ageSeconds: number;
  runner: boolean;
};

type ImageDraft = {
  id: string;
  name: string;
  path: string;
  url: string;
  osId: string;
  arch: string;
  packages: string;
  docker: boolean;
  preInstallScript: string;
  setupScript: string;
};

type ProfileDraft = {
  name: string;
  labels: string;
  imageId: string;
  bridge: string;
  dhcp: boolean;
  ipCidr: string;
  ipRange: string;
  ipGateway: string;
  ipDns: string;
  vcpus: string;
  memoryMb: string;
  diskGb: string;
  poolSize: string;
};

type Notice = {
  title: string;
  description?: string;
  type: 'success' | 'error' | 'warning';
};

const emptyImageDraft = (): ImageDraft => ({
  id: '',
  name: '',
  path: '',
  url: '',
  osId: '',
  arch: 'x86_64',
  packages: '',
  docker: false,
  preInstallScript: '',
  setupScript: '',
});

const emptyProfileDraft = (): ProfileDraft => ({
  name: '',
  labels: '',
  imageId: '',
  bridge: '',
  dhcp: false,
  ipCidr: '',
  ipRange: '',
  ipGateway: '',
  ipDns: '',
  vcpus: '0',
  memoryMb: '0',
  diskGb: '0',
  poolSize: '1',
});

const panel = {
  bg: 'rgba(255,255,255,0.04)',
  borderWidth: '1px',
  borderColor: 'rgba(255,255,255,0.1)',
  borderRadius: 'xl',
} as const;

const muted = 'rgba(255,255,255,0.58)';
const faint = 'rgba(255,255,255,0.38)';

class ApiError extends Error {
  status: number;

  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

async function apiFetch<T>(path: string, token: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set('Content-Type', 'application/json');
  if (token) headers.set('Authorization', `Bearer ${token}`);

  const res = await fetch(`${API_BASE}${path}`, { ...init, headers, cache: 'no-store' });
  if (res.status === 401) throw new ApiError(401, '認証が必要です');
  if (!res.ok) {
    let message = `HTTP ${res.status}`;
    try {
      const body = (await res.json()) as { error?: string };
      if (body.error) message = body.error;
    } catch {
      /* keep the status text */
    }
    throw new ApiError(res.status, message);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

function formatAge(seconds: number): string {
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
  const hours = Math.floor(minutes / 60);
  return `${hours}h ${minutes % 60}m`;
}

function formatUptime(seconds: number): string {
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ${minutes % 60}m`;
  return `${Math.floor(hours / 24)}d ${hours % 24}h`;
}

function statePalette(state: string): string {
  switch (state) {
    case 'running':
      return 'green';
    case 'shutoff':
      return 'gray';
    case 'paused':
      return 'orange';
    case 'crashed':
    case 'absent':
      return 'red';
    default:
      return 'purple';
  }
}

function StatCard({ label, value, help }: { label: string; value: ReactNode; help?: string }) {
  return (
    <Box {...panel} p={5}>
      <Stat.Root>
        <Stat.Label color={faint} fontSize="xs" textTransform="uppercase" letterSpacing="wide">
          {label}
        </Stat.Label>
        <Stat.ValueText color="#f7fafc" fontSize="2xl" fontWeight="bold" mt={1}>
          {value}
        </Stat.ValueText>
        {help ? (
          <Stat.HelpText color={muted} fontSize="xs" mb={0}>
            {help}
          </Stat.HelpText>
        ) : null}
      </Stat.Root>
    </Box>
  );
}

function Panel({ children }: { children: ReactNode }) {
  return (
    <Box {...panel} p={{ base: 4, md: 5 }}>
      {children}
    </Box>
  );
}

function FieldLabel({ children }: { children: ReactNode }) {
  return (
    <Field.Label color={muted} fontSize="sm" fontWeight="medium">
      {children}
    </Field.Label>
  );
}

function Mono({ children }: { children: ReactNode }) {
  return (
    <Code
      bg="rgba(255,255,255,0.12)"
      color="#f7fafc"
      px={1.5}
      py={0.5}
      borderRadius="md"
      fontSize="xs"
      wordBreak="break-all"
    >
      {children}
    </Code>
  );
}

function Labels({ labels }: { labels: string[] }) {
  if (!labels.length) return <Text color={faint}>—</Text>;
  return (
    <HStack gap={1} wrap="wrap">
      {labels.map((label) => (
        <Badge key={label} colorPalette="purple" variant="subtle">
          {label}
        </Badge>
      ))}
    </HStack>
  );
}

function ResourceSummary({ vcpus, memoryMb, diskGb }: { vcpus: number; memoryMb: number; diskGb: number }) {
  const parts = [];
  if (vcpus > 0) parts.push(`${vcpus} vCPU`);
  if (memoryMb > 0) parts.push(`${memoryMb} MiB`);
  if (diskGb > 0) parts.push(`${diskGb} GiB`);
  return <Text fontSize="sm">{parts.length ? parts.join(' / ') : 'イメージ既定'}</Text>;
}

function InfoRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <Box>
      <Text fontSize="xs" color={faint} textTransform="uppercase" letterSpacing="wide">
        {label}
      </Text>
      <Box mt={1} fontSize="sm" color="#f7fafc">
        {children}
      </Box>
    </Box>
  );
}

export default function Page() {
  const [token, setToken] = useState('');
  const [tokenDraft, setTokenDraft] = useState('');
  const [overview, setOverview] = useState<Overview | null>(null);
  const [instances, setInstances] = useState<VmInstance[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null);
  const [selectedProfile, setSelectedProfile] = useState('');
  const [settingsDraft, setSettingsDraft] = useState({ mode: 'on-demand', maxVms: '10' });
  const [giteaDraft, setGiteaDraft] = useState({
    url: '',
    registrationToken: '',
    webhookSecret: '',
    webhookUrl: '',
  });
  const [initialWebhookURL, setInitialWebhookURL] = useState('');
  const [notice, setNotice] = useState<Notice | null>(null);

  const [tokenOpen, setTokenOpen] = useState(false);
  const [imageOpen, setImageOpen] = useState(false);
  const [profileOpen, setProfileOpen] = useState(false);

  const [imageDraft, setImageDraft] = useState<ImageDraft>(emptyImageDraft);
  const [editingImage, setEditingImage] = useState<string | null>(null);
  const [profileDraft, setProfileDraft] = useState<ProfileDraft>(emptyProfileDraft);
  const [editingProfile, setEditingProfile] = useState<string | null>(null);

  useEffect(() => {
    const saved = window.localStorage.getItem(TOKEN_KEY);
    if (saved) {
      setToken(saved);
      setTokenDraft(saved);
    }
  }, []);

  useEffect(() => {
    if (!notice) return;
    const timer = window.setTimeout(() => setNotice(null), notice.type === 'error' ? 8000 : 3500);
    return () => window.clearTimeout(timer);
  }, [notice]);

  const notify = (title: string, type: Notice['type'] = 'success', description?: string) => {
    setNotice({ title, type, description });
  };

  const refresh = useCallback(async () => {
    try {
      const [nextOverview, nextInstances] = await Promise.all([
        apiFetch<Overview>('/api/v1/overview', token),
        apiFetch<VmInstance[]>('/api/v1/instances', token),
      ]);
      setOverview(nextOverview);
      setInstances(nextInstances);
      setError(null);
      setUpdatedAt(new Date());
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) setTokenOpen(true);
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [token]);

  useEffect(() => {
    void refresh();
    const id = window.setInterval(() => void refresh(), 5000);
    return () => window.clearInterval(id);
  }, [refresh]);

  const profiles = overview?.profiles ?? [];
  const images = overview?.images ?? [];

  useEffect(() => {
    if (!profiles.length) {
      if (selectedProfile) setSelectedProfile('');
      return;
    }
    if (!profiles.some((profile) => profile.name === selectedProfile)) {
      setSelectedProfile(profiles[0].name);
    }
  }, [profiles, selectedProfile]);

  useEffect(() => {
    if (overview) {
      setSettingsDraft({ mode: overview.mode, maxVms: String(overview.maxVms) });
      setGiteaDraft((current) => ({
        ...current,
        url: overview.gitea.url,
        webhookUrl: overview.gitea.webhookUrl,
      }));
      setInitialWebhookURL(overview.gitea.webhookUrl);
    }
  }, [overview?.mode, overview?.maxVms, overview?.gitea.url, overview?.gitea.webhookUrl]);

  const saveToken = () => {
    const value = tokenDraft.trim();
    if (value) window.localStorage.setItem(TOKEN_KEY, value);
    else window.localStorage.removeItem(TOKEN_KEY);
    setToken(value);
    setTokenOpen(false);
    notify(value ? 'API トークンを保存しました' : 'API トークンをクリアしました');
  };

  const saveSettings = () => {
    const maxVms = Number.parseInt(settingsDraft.maxVms, 10);
    if (!Number.isFinite(maxVms) || maxVms < 0) {
      notify('最大 VM 数は 0 以上の整数で指定してください', 'warning');
      return;
    }
    void runAction(
      'save-settings',
      () =>
        apiFetch('/api/v1/settings', token, {
          method: 'PUT',
          body: JSON.stringify({ mode: settingsDraft.mode, maxVms }),
        }),
      'スケジューリング設定を保存しました',
    );
  };

  const saveGitea = () => {
    const body: Record<string, string> = { url: giteaDraft.url.trim() };
    if (giteaDraft.registrationToken.trim()) {
      body.registrationToken = giteaDraft.registrationToken.trim();
    }
    if (giteaDraft.webhookSecret.trim()) {
      body.webhookSecret = giteaDraft.webhookSecret.trim();
    }
    if (giteaDraft.webhookUrl.trim() !== initialWebhookURL) {
      body.webhookUrl = giteaDraft.webhookUrl.trim();
    }
    void runAction(
      'save-gitea',
      () => apiFetch('/api/v1/gitea', token, { method: 'PUT', body: JSON.stringify(body) }),
      'Gitea 連携設定を保存しました',
      () => setGiteaDraft((current) => ({ ...current, registrationToken: '', webhookSecret: '' })),
    );
  };

  const runAction = async (key: string, action: () => Promise<unknown>, title: string, onSuccess?: () => void) => {
    setBusy(key);
    try {
      await action();
      onSuccess?.();
      notify(title);
      await refresh();
    } catch (err) {
      notify('操作に失敗しました', 'error', err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(null);
    }
  };

  const createVm = () => {
    if (!selectedProfile) return;
    void runAction(
      'create',
      () => apiFetch('/api/v1/instances', token, { method: 'POST', body: JSON.stringify({ profile: selectedProfile }) }),
      `VM を作成しました（${selectedProfile}）`,
    );
  };

  const reconcile = () =>
    void runAction('reconcile', () => apiFetch('/api/v1/reconcile', token, { method: 'POST' }), 'Reconcile を実行しました');

  const destroyVm = (name: string) => {
    if (!window.confirm(`${name} を削除しますか？\nディスクと seed ボリュームも削除されます。`)) return;
    void runAction(
      `destroy:${name}`,
      () => apiFetch(`/api/v1/instances/${encodeURIComponent(name)}`, token, { method: 'DELETE' }),
      `${name} を削除しました`,
    );
  };

  const openAddImage = () => {
    setEditingImage(null);
    setImageDraft(emptyImageDraft());
    setImageOpen(true);
  };

  const openEditImage = (image: Image) => {
    setEditingImage(image.id);
    setImageDraft({
      id: image.id,
      name: image.name,
      path: image.path,
      url: image.url ?? '',
      osId: image.osId,
      arch: image.arch || 'x86_64',
      packages: (image.packages ?? []).join(', '),
      docker: (image.installers ?? []).includes('docker'),
      preInstallScript: image.preInstallScript ?? '',
      setupScript: image.setupScript ?? '',
    });
    setImageOpen(true);
  };

  const saveImage = () => {
    const id = imageDraft.id.trim();
    const path = imageDraft.path.trim();
    const url = imageDraft.url.trim();
    const osId = imageDraft.osId.trim();
    if (!id || (!path && !url) || !osId) {
      notify('ID・OS ID・パスまたは URL は必須です', 'warning');
      return;
    }
    const packages = imageDraft.packages
      .split(',')
      .map((value) => value.trim())
      .filter(Boolean);
    void runAction(
      'save-image',
      () =>
        apiFetch('/api/v1/images', token, {
          method: 'POST',
          body: JSON.stringify({
            id,
            name: imageDraft.name.trim() || id,
            path,
            url,
            osId,
            arch: imageDraft.arch,
            ...(packages.length ? { packages } : {}),
            installers: imageDraft.docker ? ['docker'] : [],
            ...(imageDraft.preInstallScript.trim()
              ? { preInstallScript: imageDraft.preInstallScript.trim() }
              : {}),
            ...(imageDraft.setupScript.trim() ? { setupScript: imageDraft.setupScript.trim() } : {}),
          }),
        }),
      editingImage ? 'イメージを更新しました' : 'イメージを追加しました',
      () => setImageOpen(false),
    );
  };

  const deleteImage = (image: Image) => {
    if (!window.confirm(`イメージ ${image.id} を削除しますか？\n使用中のプロファイルがある場合は削除できません。`)) return;
    void runAction(
      `delete-image:${image.id}`,
      () => apiFetch(`/api/v1/images/${encodeURIComponent(image.id)}`, token, { method: 'DELETE' }),
      `イメージ ${image.id} を削除しました`,
    );
  };

  const openAddProfile = () => {
    const draft = emptyProfileDraft();
    draft.imageId = images[0]?.id ?? '';
    setEditingProfile(null);
    setProfileDraft(draft);
    setProfileOpen(true);
  };

  const openEditProfile = (profile: Profile) => {
    setEditingProfile(profile.name);
    setProfileDraft({
      name: profile.name,
      labels: (profile.labels ?? []).join(', '),
      imageId: profile.imageId,
      bridge: profile.bridge ?? '',
      dhcp: profile.dhcp ?? false,
      ipCidr: profile.ipCidr ?? '',
      ipRange: profile.ipRange ?? '',
      ipGateway: profile.ipGateway ?? '',
      ipDns: (profile.ipDns ?? []).join(', '),
      vcpus: String(profile.vcpus ?? 0),
      memoryMb: String(profile.memoryMb ?? 0),
      diskGb: String(profile.diskGb ?? 0),
      poolSize: String(profile.poolSize ?? 0),
    });
    setProfileOpen(true);
  };

  const saveProfile = () => {
    const name = profileDraft.name.trim();
    const imageId = profileDraft.imageId;
    if (!name || !imageId) {
      notify('名前とイメージは必須です', 'warning');
      return;
    }
    const labels = profileDraft.labels
      .split(',')
      .map((value) => value.trim())
      .filter(Boolean);
    const number = (value: string) => {
      const parsed = Number.parseInt(value, 10);
      return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
    };
    void runAction(
      'save-profile',
      () =>
        apiFetch('/api/v1/profiles', token, {
          method: 'POST',
          body: JSON.stringify({
            name,
            labels,
            imageId,
            bridge: profileDraft.bridge.trim(),
            dhcp: profileDraft.dhcp,
            ipCidr: profileDraft.dhcp ? '' : profileDraft.ipCidr.trim(),
            ipRange: profileDraft.dhcp ? '' : profileDraft.ipRange.trim(),
            ipGateway: profileDraft.dhcp ? '' : profileDraft.ipGateway.trim(),
            ipDns: profileDraft.dhcp
              ? []
              : profileDraft.ipDns
                  .split(',')
                  .map((value) => value.trim())
                  .filter(Boolean),
            vcpus: number(profileDraft.vcpus),
            memoryMb: number(profileDraft.memoryMb),
            diskGb: number(profileDraft.diskGb),
            poolSize: number(profileDraft.poolSize),
          }),
        }),
      editingProfile ? 'ラベル設定を更新しました' : 'ラベル設定を追加しました',
      () => setProfileOpen(false),
    );
  };

  const deleteProfile = (profile: Profile) => {
    if (
      !window.confirm(
        `ラベル設定 ${profile.name} を削除しますか？\n既存の VM はジョブ終了まで残ります（新規作成は停止します）。`,
      )
    )
      return;
    void runAction(
      `delete-profile:${profile.name}`,
      () => apiFetch(`/api/v1/profiles/${encodeURIComponent(profile.name)}`, token, { method: 'DELETE' }),
      `ラベル設定 ${profile.name} を削除しました`,
    );
  };

  const running = instances.filter((inst) => inst.state === 'running').length;
  const stopped = instances.length - running;
  const dns = overview?.ip.dns ?? [];

  const inputStyle = {
    bg: 'rgba(255,255,255,0.06)',
    borderColor: 'rgba(255,255,255,0.16)',
    color: '#f7fafc',
    _placeholder: { color: 'rgba(255,255,255,0.35)' },
  } as const;

  const inputInline = {
    backgroundColor: 'rgba(0,0,0,0.28)',
    color: '#f7fafc',
  } as const;

  return (
    <Box minH="100vh" bg="#171923" color="#f7fafc">
      <Box
        borderBottomWidth="1px"
        borderColor="rgba(255,255,255,0.12)"
        style={{ background: 'linear-gradient(90deg, #322659 0%, #1a365d 100%)' }}
      >
        <Container maxW="7xl" py={{ base: 6, md: 8 }}>
          <Flex
            justify="space-between"
            align={{ base: 'flex-start', md: 'center' }}
            direction={{ base: 'column', md: 'row' }}
            gap={4}
          >
            <Box>
              <Heading size="lg" letterSpacing="tight">
                gitea-actions-vm
              </Heading>
              <Text color="rgba(255,255,255,0.7)" mt={1}>
                イメージとラベル別リソースを管理する Gitea Actions ランナー VM コンソール
              </Text>
            </Box>
            <HStack gap={2}>
              <Button
                size="sm"
                variant="outline"
                color="rgba(255,255,255,0.9)"
                borderColor="rgba(255,255,255,0.25)"
                onClick={() => void refresh()}
              >
                更新
              </Button>
              <Button size="sm" variant="ghost" color="rgba(255,255,255,0.9)" onClick={() => setTokenOpen(true)}>
                API トークン
              </Button>
            </HStack>
          </Flex>
        </Container>
      </Box>

      <Container maxW="7xl" py={8}>
        {error ? (
          <Alert.Root status="error" mb={6} borderRadius="lg" bg="rgba(254,178,178,0.08)">
            <Alert.Indicator />
            <Alert.Content>
              <Alert.Title>管理 API に接続できません</Alert.Title>
              <Alert.Description fontSize="sm">
                {error} — <Code>gitea-actions-vm serve</Code> が動作しているか、API の URL を確認してください。
              </Alert.Description>
            </Alert.Content>
          </Alert.Root>
        ) : null}

        {loading && !overview ? (
          <Flex justify="center" py={24}>
            <Spinner size="xl" color="#b794f4" />
          </Flex>
        ) : null}

        {overview ? (
          <Tabs.Root defaultValue="overview" colorPalette="purple" variant="line">
            <Tabs.List borderColor="rgba(255,255,255,0.12)" gap={1}>
              <Tabs.Trigger value="overview" color="rgba(255,255,255,0.85)" px={4} py={2}>
                概要
              </Tabs.Trigger>
              <Tabs.Trigger value="instances" color="rgba(255,255,255,0.85)" px={4} py={2}>
                ランナー VM
              </Tabs.Trigger>
              <Tabs.Trigger value="images" color="rgba(255,255,255,0.85)" px={4} py={2}>
                イメージ
              </Tabs.Trigger>
              <Tabs.Trigger value="profiles" color="rgba(255,255,255,0.85)" px={4} py={2}>
                ラベル設定
              </Tabs.Trigger>
            </Tabs.List>

            <Tabs.Content value="overview" pt={6}>
              <SimpleGrid columns={{ base: 1, md: 2, lg: 5 }} gap={4} mb={6}>
                <StatCard
                  label="最大 VM 数"
                  value={overview.maxVms > 0 ? overview.maxVms : '∞'}
                  help={overview.mode === 'on-demand' ? 'オンデマンド（ジョブごとに作成）' : '常時プール'}
                />
                <StatCard
                  label="VM の状態"
                  value={running}
                  help={
                    instances.length === 0
                      ? 'VM なし'
                      : stopped > 0
                        ? `${stopped} 台が停止中（回収待ち）`
                        : 'すべて稼働中'
                  }
                />
                <StatCard
                  label="待機ジョブ"
                  value={overview.queued}
                  help={overview.queued > 0 ? '最大 VM 数に達したため順番待ち' : '待機なし'}
                />
                <StatCard label="イメージ" value={images.length} help="登録済みの cloud image" />
                <StatCard
                  label="ラベル設定"
                  value={profiles.length}
                  help={overview.gitea.configured ? 'Gitea ランナー有効' : 'Gitea 未設定（idle VM）'}
                />
              </SimpleGrid>

              <SimpleGrid columns={{ base: 1, xl: 2 }} gap={6}>
                <Panel>
                  <Heading size="md">ネットワークと IP</Heading>
                  <Text fontSize="sm" color={muted} mt={1}>
                    cloud-init が各 VM に静的設定します。
                  </Text>
                  <SimpleGrid columns={{ base: 1, md: 2 }} gap={4} mt={4}>
                    <InfoRow label="接続先">
                      <Mono>
                        {overview.network.mode === 'bridge'
                          ? `bridge ${overview.network.bridge}`
                          : `network ${overview.network.network}`}
                      </Mono>
                    </InfoRow>
                    <InfoRow label="サブネット">
                      <Mono>{overview.ip.cidr}</Mono>
                    </InfoRow>
                    <InfoRow label="IP レンジ">
                      <Mono>{overview.ip.range}</Mono>
                    </InfoRow>
                    <InfoRow label="ゲートウェイ">
                      <Mono>{overview.ip.gateway}</Mono>
                    </InfoRow>
                    <InfoRow label="DNS">
                      <Mono>{dns.length ? dns.join(', ') : '—'}</Mono>
                    </InfoRow>
                    <InfoRow label="IP モード">
                      <Badge colorPalette={overview.dhcp ? 'blue' : 'green'} variant="subtle">
                        {overview.dhcp ? 'DHCP' : '静的'}
                      </Badge>
                    </InfoRow>
                    <InfoRow label="MAC プレフィックス">
                      <Mono>{overview.ip.macPrefix}</Mono>
                    </InfoRow>
                  </SimpleGrid>
                </Panel>

                <Panel>
                  <Heading size="md">ランナーとコントローラ</Heading>
                  <Text fontSize="sm" color={muted} mt={1}>
                    1 ジョブごとに VM を作成・削除します。
                  </Text>
                  <SimpleGrid columns={{ base: 1, md: 2 }} gap={4} mt={4}>
                    <InfoRow label="Gitea">
                      {overview.gitea.configured ? (
                        <Mono>{overview.gitea.url}</Mono>
                      ) : (
                        <Badge colorPalette="orange" variant="subtle">
                          未設定
                        </Badge>
                      )}
                    </InfoRow>
                    <InfoRow label="ランナー">
                      <HStack gap={2} wrap="wrap">
                        <Badge variant="subtle">{overview.gitea.runnerVersion}</Badge>
                        <Badge colorPalette={overview.gitea.ephemeral ? 'green' : 'gray'} variant="subtle">
                          {overview.gitea.ephemeral ? 'ephemeral' : 'persistent'}
                        </Badge>
                        <Badge colorPalette={overview.gitea.sudo ? 'orange' : 'green'} variant="subtle">
                          sudo {overview.gitea.sudo ? 'on' : 'off'}
                        </Badge>
                      </HStack>
                    </InfoRow>
                    <InfoRow label="カタログ">
                      <Mono>{overview.catalogFile}</Mono>
                    </InfoRow>
                    <InfoRow label="ライフサイクル">
                      <Text fontSize="sm">
                        reconcile {overview.controller.reconcileInterval} / 最大 {overview.controller.maxLifetime}
                      </Text>
                    </InfoRow>
                    <InfoRow label="ストレージプール">
                      <Mono>{overview.storage.pool}</Mono>
                    </InfoRow>
                    <InfoRow label="コントローラ">
                      <Text fontSize="sm">
                        稼働 {formatUptime(overview.uptimeSeconds)} / v{overview.version}
                      </Text>
                    </InfoRow>
                  </SimpleGrid>
                </Panel>
              </SimpleGrid>

              <Box mt={6}>
                <Panel>
                  <Heading size="md">スケジューリング</Heading>
                  <Text fontSize="sm" color={muted} mt={1}>
                    ジョブ開始時に VM を作るか、常時プールを維持するか、および最大 VM 数を設定します。
                  </Text>
                  <SimpleGrid columns={{ base: 1, md: 2 }} gap={4} mt={4}>
                    <Field.Root>
                      <FieldLabel>モード</FieldLabel>
                      <NativeSelect.Root>
                        <NativeSelect.Field
                          id="settings-mode"
                          value={settingsDraft.mode}
                          onChange={(event) => setSettingsDraft({ ...settingsDraft, mode: event.target.value })}
                          {...inputStyle}
                        >
                          <option value="on-demand">on-demand（ジョブ開始時に作成・完了で削除）</option>
                          <option value="pool">pool（常時 poolSize 台を維持）</option>
                        </NativeSelect.Field>
                        <NativeSelect.Indicator />
                      </NativeSelect.Root>
                    </Field.Root>
                    <Field.Root>
                      <FieldLabel>最大 VM 数</FieldLabel>
                      <Input style={inputInline}
                        id="settings-max-vms"
                        type="number"
                        min={0}
                        value={settingsDraft.maxVms}
                        onChange={(event) => setSettingsDraft({ ...settingsDraft, maxVms: event.target.value })}
                        {...inputStyle}
                      />
                      <Field.HelperText color={faint} fontSize="xs">
                        0 で無制限。全プロファイル合計の上限です。
                      </Field.HelperText>
                    </Field.Root>
                  </SimpleGrid>
                  <Flex justify="flex-end" mt={4}>
                    <Button
                      size="sm"
                      colorPalette="purple"
                      onClick={saveSettings}
                      loading={busy === 'save-settings'}
                      loadingText="保存中"
                    >
                      設定を保存
                    </Button>
                  </Flex>
                </Panel>
              </Box>

              <Box mt={6} id="gitea-settings">
                <Panel>
                  <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                    <Box>
                      <Heading size="md">Gitea 連携</Heading>
                      <Text fontSize="sm" color={muted} mt={1}>
                        Gitea の URL とランナー登録トークン、webhook シークレットを設定します。
                        トークン・シークレットは空欄なら既存値を維持します。
                      </Text>
                    </Box>
                    <HStack gap={2}>
                      <Badge colorPalette={overview.gitea.configured ? 'green' : 'orange'} variant="subtle">
                        {overview.gitea.configured ? '接続設定済み' : '未設定'}
                      </Badge>
                      <Badge colorPalette={overview.gitea.webhookConfigured ? 'green' : 'orange'} variant="subtle">
                        {overview.gitea.webhookConfigured ? 'webhook 署名設定済み' : 'webhook 未設定'}
                      </Badge>
                    </HStack>
                  </Flex>
                  <SimpleGrid columns={{ base: 1, md: 2 }} gap={4} mt={4}>
                    <Field.Root>
                      <FieldLabel>Gitea URL</FieldLabel>
                      <Input
                        style={inputInline}
                        id="gitea-url"
                        placeholder="https://gitea.example.com"
                        value={giteaDraft.url}
                        onChange={(event) => setGiteaDraft({ ...giteaDraft, url: event.target.value })}
                        {...inputStyle}
                      />
                    </Field.Root>
                    <Field.Root>
                      <FieldLabel>Webhook URL（Gitea に登録）</FieldLabel>
                      <Input
                        style={inputInline}
                        id="gitea-webhook-url"
                        placeholder="https://gitea-actions.example.com/webhook"
                        value={giteaDraft.webhookUrl}
                        onChange={(event) => setGiteaDraft({ ...giteaDraft, webhookUrl: event.target.value })}
                        {...inputStyle}
                      />
                      <Field.HelperText color={faint} fontSize="xs">
                        公開 URL。空欄なら `GAV_WEBHOOK_ADDR` / `GAV_WEBHOOK_URL` から自動設定。
                        イベントは Workflow Jobs / Content-Type: application/json。
                      </Field.HelperText>
                    </Field.Root>
                    <Field.Root>
                      <FieldLabel>ランナー登録トークン</FieldLabel>
                      <Input
                        style={inputInline}
                        id="gitea-token"
                        type="password"
                        placeholder={overview.gitea.configured ? '設定済み（変更する場合のみ入力）' : '登録トークン'}
                        value={giteaDraft.registrationToken}
                        onChange={(event) => setGiteaDraft({ ...giteaDraft, registrationToken: event.target.value })}
                        {...inputStyle}
                      />
                      <Field.HelperText color={faint} fontSize="xs">
                        リポジトリ／組織／インスタンス全体の登録トークンを使用できます。
                        System Webhook と組み合わせると全リポジトリを扱えます。
                      </Field.HelperText>
                    </Field.Root>
                    <Field.Root>
                      <FieldLabel>Webhook シークレット</FieldLabel>
                      <Input
                        style={inputInline}
                        id="gitea-webhook-secret"
                        type="password"
                        placeholder={
                          overview.gitea.webhookConfigured ? '設定済み（変更する場合のみ入力）' : 'ランダムな文字列'
                        }
                        value={giteaDraft.webhookSecret}
                        onChange={(event) => setGiteaDraft({ ...giteaDraft, webhookSecret: event.target.value })}
                        {...inputStyle}
                      />
                    </Field.Root>
                  </SimpleGrid>
                  <Flex justify="flex-end" mt={4}>
                    <Button
                      size="sm"
                      colorPalette="purple"
                      onClick={saveGitea}
                      loading={busy === 'save-gitea'}
                      loadingText="保存中"
                    >
                      Gitea 設定を保存
                    </Button>
                  </Flex>
                </Panel>
              </Box>
            </Tabs.Content>

            <Tabs.Content value="instances" pt={6}>
              <Panel>
                <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                  <Box>
                    <Heading size="md">ランナー VM</Heading>
                    <Text fontSize="sm" color={muted} mt={1}>
                      プロファイル（ラベル）ごとに VM を維持し、1 ジョブ終了後に自動で入れ替えます。
                      {overview.queued > 0 ? ` 待機中: ${overview.queued} ジョブ` : ''}
                    </Text>
                  </Box>
                  <HStack gap={2} wrap="wrap">
                    <NativeSelect.Root width="220px" disabled={!profiles.length}>
                      <NativeSelect.Field
                        id="vm-profile"
                        value={selectedProfile}
                        onChange={(event) => setSelectedProfile(event.target.value)}
                        {...inputStyle}
                      >
                        {profiles.map((profile) => (
                          <option key={profile.name} value={profile.name}>
                            {profile.name} ({(profile.labels ?? []).join(', ') || 'idle'})
                          </option>
                        ))}
                      </NativeSelect.Field>
                      <NativeSelect.Indicator />
                    </NativeSelect.Root>
                    <Button
                      size="sm"
                      colorPalette="purple"
                      onClick={createVm}
                      disabled={!profiles.length}
                      loading={busy === 'create'}
                      loadingText="作成中"
                    >
                      VM を作成
                    </Button>
                    <Button
                      size="sm"
                      variant="outline"
                      color="#f7fafc"
                      borderColor="rgba(255,255,255,0.2)"
                      onClick={reconcile}
                      loading={busy === 'reconcile'}
                      loadingText="実行中"
                    >
                      Reconcile
                    </Button>
                  </HStack>
                </Flex>

                <Box mt={4} overflowX="auto">
                  <Table.Root size="sm" variant="line" color="#f7fafc">
                    <Table.Header>
                      <Table.Row>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">名前</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">プロファイル</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ジョブ</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">状態</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">IP</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ラベル</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">リソース</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" textAlign="end">経過</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" />
                      </Table.Row>
                    </Table.Header>
                    <Table.Body>
                      {instances.map((inst) => (
                        <Table.Row key={inst.name}>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Text fontWeight="semibold">{inst.name}</Text>
                            <Text fontSize="xs" color={faint}>
                              {inst.osId} / {inst.imageId}
                            </Text>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>{inst.profile || 'default'}</Mono>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Text fontSize="xs">{inst.jobId ? `#${inst.jobId}` : '—'}</Text>
                            {inst.repo ? (
                              <Text fontSize="xs" color={faint}>
                                {inst.repo}
                              </Text>
                            ) : null}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Badge colorPalette={statePalette(inst.state)} variant="subtle">
                              {inst.state}
                            </Badge>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>{inst.dhcp ? 'DHCP' : inst.ip}</Mono>
                            {inst.bridge ? (
                              <Text fontSize="xs" color={faint}>
                                bridge {inst.bridge}
                              </Text>
                            ) : inst.network ? (
                              <Text fontSize="xs" color={faint}>
                                network {inst.network}
                              </Text>
                            ) : null}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Labels labels={inst.labels ?? []} />
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Text fontSize="xs" color="rgba(255,255,255,0.72)">
                              {inst.vcpus} vCPU / {inst.memoryMb} MiB / {inst.diskGb} GiB
                            </Text>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                            {formatAge(inst.ageSeconds)}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                            <Button
                              size="xs"
                              colorPalette="red"
                              variant="ghost"
                              onClick={() => destroyVm(inst.name)}
                              loading={busy === `destroy:${inst.name}`}
                              loadingText="削除中"
                            >
                              削除
                            </Button>
                          </Table.Cell>
                        </Table.Row>
                      ))}
                    </Table.Body>
                  </Table.Root>
                </Box>
                {instances.length === 0 ? (
                  <Box textAlign="center" py={12} color={faint}>
                    <Text>管理下の VM はありません。</Text>
                    <Text fontSize="sm" mt={1}>
                      {overview.mode === 'on-demand'
                        ? 'ジョブが queued になると Gitea webhook 経由で VM が作成されます。'
                        : '「VM を作成」で 1 台起動するか、プロファイルのプールサイズを設定して Reconcile してください。'}
                    </Text>
                  </Box>
                ) : null}
              </Panel>

              {overview.queue.length > 0 ? (
                <Box mt={6}>
                  <Panel>
                    <Heading size="md">待機キュー</Heading>
                    <Text fontSize="sm" color={muted} mt={1}>
                      最大 VM 数に達したため、空きが出るまで順番に待っています（先入れ先出し）。
                    </Text>
                    <Box mt={4} overflowX="auto">
                      <Table.Root size="sm" variant="line" color="#f7fafc">
                        <Table.Header>
                          <Table.Row>
                            <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" textAlign="end">順番</Table.ColumnHeader>
                            <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ジョブ</Table.ColumnHeader>
                            <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">リポジトリ</Table.ColumnHeader>
                            <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ラベル</Table.ColumnHeader>
                            <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" textAlign="end">待機時間</Table.ColumnHeader>
                          </Table.Row>
                        </Table.Header>
                        <Table.Body>
                          {overview.queue.map((job) => (
                            <Table.Row key={job.jobId}>
                              <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                                {job.position}
                              </Table.Cell>
                              <Table.Cell borderColor="rgba(255,255,255,0.08)">
                                <Text fontSize="xs">#{job.jobId}</Text>
                              </Table.Cell>
                              <Table.Cell borderColor="rgba(255,255,255,0.08)">
                                <Text fontSize="xs" color="rgba(255,255,255,0.72)">
                                  {job.repo || '—'}
                                </Text>
                              </Table.Cell>
                              <Table.Cell borderColor="rgba(255,255,255,0.08)">
                                <Labels labels={job.labels ?? []} />
                              </Table.Cell>
                              <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                                {formatAge(job.waitingSeconds)}
                              </Table.Cell>
                            </Table.Row>
                          ))}
                        </Table.Body>
                      </Table.Root>
                    </Box>
                  </Panel>
                </Box>
              ) : null}
            </Tabs.Content>

            <Tabs.Content value="images" pt={6}>
              <Panel>
                <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                  <Box>
                    <Heading size="md">イメージ</Heading>
                    <Text fontSize="sm" color={muted} mt={1}>
                      ホスト上の qcow2 cloud image を登録します。ラベル設定から参照します。
                    </Text>
                  </Box>
                  <Button size="sm" colorPalette="purple" onClick={openAddImage}>
                    イメージを追加
                  </Button>
                </Flex>
                <Box mt={4} overflowX="auto">
                  <Table.Root size="sm" variant="line" color="#f7fafc">
                    <Table.Header>
                      <Table.Row>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ID</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">表示名</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">パス</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">OS / Arch</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">追加パッケージ</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" />
                      </Table.Row>
                    </Table.Header>
                    <Table.Body>
                      {images.map((image) => (
                        <Table.Row key={image.id}>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>{image.id}</Mono>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">{image.name}</Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>{image.path || '（ダウンロード待ち）'}</Mono>
                            {image.url ? (
                              <Text fontSize="xs" color={faint} wordBreak="break-all">
                                URL: {image.url}
                              </Text>
                            ) : null}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            {image.osId} / {image.arch}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <HStack gap={1} wrap="wrap">
                              {(image.packages ?? []).length ? (
                                <Labels labels={image.packages ?? []} />
                              ) : (
                                <Text fontSize="xs" color={faint}>
                                  既定（GAV_CLOUD_INIT_PACKAGES）
                                </Text>
                              )}
                              {(image.installers ?? []).includes('docker') && (
                                <Badge colorPalette="blue" variant="subtle">Docker</Badge>
                              )}
                              {image.preInstallScript ? (
                                <Badge colorPalette="orange" variant="subtle">pre</Badge>
                              ) : null}
                              {image.setupScript ? (
                                <Badge colorPalette="purple" variant="subtle">setup</Badge>
                              ) : null}
                            </HStack>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                            <HStack justify="flex-end" gap={1}>
                              <Button size="xs" variant="ghost" color="#f7fafc" onClick={() => openEditImage(image)}>
                                編集
                              </Button>
                              <Button
                                size="xs"
                                colorPalette="red"
                                variant="ghost"
                                onClick={() => deleteImage(image)}
                                loading={busy === `delete-image:${image.id}`}
                                loadingText="削除中"
                              >
                                削除
                              </Button>
                            </HStack>
                          </Table.Cell>
                        </Table.Row>
                      ))}
                    </Table.Body>
                  </Table.Root>
                </Box>
                {images.length === 0 ? (
                  <Box textAlign="center" py={12} color={faint}>
                    <Text>イメージがありません。「イメージを追加」から qcow2 を登録してください。</Text>
                  </Box>
                ) : null}
              </Panel>
            </Tabs.Content>

            <Tabs.Content value="profiles" pt={6}>
              <Panel>
                <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                  <Box>
                    <Heading size="md">ラベル設定（プロファイル）</Heading>
                    <Text fontSize="sm" color={muted} mt={1}>
                      Gitea の runs-on ラベルごとに、イメージ・ブリッジ・IP/DHCP・vCPU・メモリ・ディスク・プールサイズを設定します。
                    </Text>
                  </Box>
                  <Button size="sm" colorPalette="purple" onClick={openAddProfile} disabled={!images.length}>
                    ラベル設定を追加
                  </Button>
                </Flex>
                <Box mt={4} overflowX="auto">
                  <Table.Root size="sm" variant="line" color="#f7fafc">
                    <Table.Header>
                      <Table.Row>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">名前</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ラベル</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">イメージ</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">ブリッジ</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">IP</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)">リソース</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" textAlign="end">プール</Table.ColumnHeader>
                        <Table.ColumnHeader color={muted} borderColor="rgba(255,255,255,0.1)" />
                      </Table.Row>
                    </Table.Header>
                    <Table.Body>
                      {profiles.map((profile) => (
                        <Table.Row key={profile.name}>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Text fontWeight="semibold">{profile.name}</Text>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Labels labels={profile.labels ?? []} />
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>{profile.imageId}</Mono>
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <Mono>
                              {profile.bridge ||
                                (overview.network.mode === 'bridge'
                                  ? overview.network.bridge
                                  : overview.network.network)}
                            </Mono>
                            {profile.bridge ? null : (
                              <Text fontSize="xs" color={faint}>
                                既定
                              </Text>
                            )}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            {profile.dhcp ? (
                              <Badge colorPalette="blue" variant="subtle">
                                DHCP
                              </Badge>
                            ) : profile.ipCidr ? (
                              <>
                                <Mono>{profile.ipCidr}</Mono>
                                <Text fontSize="xs" color={faint}>
                                  {profile.ipRange} / gw {profile.ipGateway}
                                </Text>
                              </>
                            ) : (
                              <Text fontSize="xs" color={faint}>
                                {overview.dhcp ? 'DHCP（グローバル）' : 'グローバル'}
                              </Text>
                            )}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)">
                            <ResourceSummary
                              vcpus={profile.vcpus}
                              memoryMb={profile.memoryMb}
                              diskGb={profile.diskGb}
                            />
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                            {profile.poolSize}
                          </Table.Cell>
                          <Table.Cell borderColor="rgba(255,255,255,0.08)" textAlign="end">
                            <HStack justify="flex-end" gap={1}>
                              <Button size="xs" variant="ghost" color="#f7fafc" onClick={() => openEditProfile(profile)}>
                                編集
                              </Button>
                              <Button
                                size="xs"
                                colorPalette="red"
                                variant="ghost"
                                onClick={() => deleteProfile(profile)}
                                loading={busy === `delete-profile:${profile.name}`}
                                loadingText="削除中"
                              >
                                削除
                              </Button>
                            </HStack>
                          </Table.Cell>
                        </Table.Row>
                      ))}
                    </Table.Body>
                  </Table.Root>
                </Box>
                {profiles.length === 0 ? (
                  <Box textAlign="center" py={12} color={faint}>
                    <Text>ラベル設定がありません。</Text>
                    <Text fontSize="sm" mt={1}>
                      イメージを追加してから、ラベルとリソースを設定してください。
                    </Text>
                  </Box>
                ) : null}
              </Panel>
            </Tabs.Content>
          </Tabs.Root>
        ) : null}

        {overview ? (
          <Flex mt={6} justify="space-between" wrap="wrap" gap={2} color="rgba(255,255,255,0.35)" fontSize="xs">
            <Text>API: {API_BASE || 'same origin'} / 5 秒ごとに自動更新</Text>
            <Text>{updatedAt ? `最終更新 ${updatedAt.toLocaleTimeString('ja-JP')}` : '未更新'}</Text>
          </Flex>
        ) : null}
      </Container>

      <Dialog.Root open={tokenOpen} onOpenChange={(details) => setTokenOpen(details.open)}>
        <Dialog.Backdrop bg="rgba(0,0,0,0.7)" />
        <Dialog.Positioner>
          <Dialog.Content bg="#1a202c" color="#f7fafc" borderWidth="1px" borderColor="rgba(255,255,255,0.12)" borderRadius="xl">
            <Dialog.Header>
              <Dialog.Title fontSize="lg">管理 API トークン</Dialog.Title>
            </Dialog.Header>
            <Dialog.CloseTrigger color="rgba(255,255,255,0.6)" />
            <Dialog.Body>
              <Text fontSize="sm" color={muted} mb={3}>
                サーバで <Code>GAV_HTTP_TOKEN</Code> を設定した場合に入力してください。ブラウザの localStorage
                に保存されます。
              </Text>
              <Input style={inputInline}
                type="password"
                placeholder="トークン"
                value={tokenDraft}
                onChange={(event) => setTokenDraft(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === 'Enter') saveToken();
                }}
                autoFocus
                {...inputStyle}
              />
            </Dialog.Body>
            <Dialog.Footer>
              <Button
                variant="ghost"
                color="#f7fafc"
                mr={3}
                onClick={() => {
                  window.localStorage.removeItem(TOKEN_KEY);
                  setToken('');
                  setTokenDraft('');
                  setTokenOpen(false);
                }}
              >
                クリア
              </Button>
              <Button colorPalette="purple" onClick={saveToken}>
                保存
              </Button>
            </Dialog.Footer>
          </Dialog.Content>
        </Dialog.Positioner>
      </Dialog.Root>

      <Dialog.Root open={imageOpen} onOpenChange={(details) => setImageOpen(details.open)} size="xl">
        <Dialog.Backdrop bg="rgba(0,0,0,0.7)" />
        <Dialog.Positioner>
          <Dialog.Content bg="#1a202c" color="#f7fafc" borderWidth="1px" borderColor="rgba(255,255,255,0.12)" borderRadius="xl">
            <Dialog.Header>
              <Dialog.Title fontSize="lg">
                {editingImage ? `イメージ ${editingImage} を編集` : 'イメージを追加'}
              </Dialog.Title>
            </Dialog.Header>
            <Dialog.CloseTrigger color="rgba(255,255,255,0.6)" />
            <Dialog.Body>
              <SimpleGrid columns={{ base: 1, md: 2 }} gap={4}>
                <Field.Root required>
                  <FieldLabel>ID</FieldLabel>
                  <Input style={inputInline}
                    id="image-id"
                    placeholder="debian12"
                    value={imageDraft.id}
                    disabled={editingImage !== null}
                    onChange={(event) => setImageDraft({ ...imageDraft, id: event.target.value })}
                    {...inputStyle}
                  />
                </Field.Root>
                <Field.Root>
                  <FieldLabel>表示名</FieldLabel>
                  <Input style={inputInline}
                    id="image-name"
                    placeholder="Debian 12"
                    value={imageDraft.name}
                    onChange={(event) => setImageDraft({ ...imageDraft, name: event.target.value })}
                    {...inputStyle}
                  />
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>qcow2 URL（任意）</FieldLabel>
                  <Input
                    style={inputInline}
                    id="image-url"
                    placeholder="https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img"
                    value={imageDraft.url}
                    onChange={(event) => setImageDraft({ ...imageDraft, url: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    URL を指定するとコントローラがダウンロードしてキャッシュします
                    （`GAV_IMAGE_CACHE_DIR`、既定 `GAV_STATE_DIR/images`）。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>qcow2 ファイルのパス（URL 指定時は空欄可）</FieldLabel>
                  <Input style={inputInline}
                    id="image-path"
                    placeholder="/var/lib/libvirt/images/debian-12-genericcloud-amd64.qcow2"
                    value={imageDraft.path}
                    onChange={(event) => setImageDraft({ ...imageDraft, path: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    URL を指定した場合は空欄にできます。パスを指定する場合は
                    コントローラ（ホスト）から読める絶対パスにしてください。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root required>
                  <FieldLabel>OS ID（osinfo short-id）</FieldLabel>
                  <Input style={inputInline}
                    id="image-osid"
                    placeholder="debian12"
                    value={imageDraft.osId}
                    onChange={(event) => setImageDraft({ ...imageDraft, osId: event.target.value })}
                    {...inputStyle}
                  />
                </Field.Root>
                <Field.Root>
                  <FieldLabel>アーキテクチャ</FieldLabel>
                  <NativeSelect.Root>
                    <NativeSelect.Field
                      id="image-arch"
                      value={imageDraft.arch}
                      onChange={(event) => setImageDraft({ ...imageDraft, arch: event.target.value })}
                      {...inputStyle}
                    >
                      <option value="x86_64">x86_64</option>
                      <option value="aarch64">aarch64</option>
                    </NativeSelect.Field>
                    <NativeSelect.Indicator />
                  </NativeSelect.Root>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>パッケージ導入前スクリプト（任意・root 実行）</FieldLabel>
                  <Textarea
                    id="image-pre-install-script"
                    placeholder={'# 例: apt ミラーやプロキシを設定\n# git / nodejs の導入より前に実行されます'}
                    value={imageDraft.preInstallScript}
                    onChange={(event) => setImageDraft({ ...imageDraft, preInstallScript: event.target.value })}
                    rows={3}
                    fontFamily="mono"
                    fontSize="sm"
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    cloud-init の bootcmd として、git / nodejs などのパッケージ導入前に
                    root で実行されます。apt ミラー、プロキシ、追加リポジトリの設定向けです。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>追加パッケージ（ライブラリ）</FieldLabel>
                  <Input style={inputInline}
                    id="image-packages"
                    placeholder="git, nodejs, jq"
                    value={imageDraft.packages}
                    onChange={(event) => setImageDraft({ ...imageDraft, packages: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    カンマ区切り。OS ごとにパッケージ名が異なる場合に指定します
                    （例: Debian/Ubuntu は `libvirt-dev`、RHEL/Fedora は `libvirt-devel`、
                    `libssl-dev` / `openssl-devel` など）。空欄なら
                    `GAV_CLOUD_INIT_PACKAGES` の既定値（git, nodejs）を使います。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <Checkbox.Root
                    checked={imageDraft.docker}
                    onCheckedChange={(details) =>
                      setImageDraft({ ...imageDraft, docker: details.checked === true })
                    }
                  >
                    <Checkbox.HiddenInput />
                    <Checkbox.Control>
                      <Checkbox.Indicator />
                    </Checkbox.Control>
                    <Checkbox.Label color="#f7fafc">
                      Docker CE を公式リポジトリからインストールする
                    </Checkbox.Label>
                  </Checkbox.Root>
                  <Field.HelperText color={faint} fontSize="xs">
                    Debian/Ubuntu の cloud image 向け。download.docker.com の公式 apt
                    リポジトリを使い、docker-ce / buildx / compose plugin を導入します。
                    非 root ランナーは docker グループに追加されます。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>パッケージ導入後セットアップ（任意・root 実行）</FieldLabel>
                  <Textarea
                    id="image-setup-script"
                    placeholder={'apt-get install -y jq\n# 例: curl -fsSL https://example.com/setup.sh | sh'}
                    value={imageDraft.setupScript}
                    onChange={(event) => setImageDraft({ ...imageDraft, setupScript: event.target.value })}
                    rows={4}
                    fontFamily="mono"
                    fontSize="sm"
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    cloud-init の runcmd として、パッケージ導入と Docker 導入の後、
                    ランナー登録の前に root で実行されます。信頼できる内容だけを
                    入力してください。
                  </Field.HelperText>
                </Field.Root>
              </SimpleGrid>
            </Dialog.Body>
            <Dialog.Footer>
              <Button variant="ghost" color="#f7fafc" mr={3} onClick={() => setImageOpen(false)}>
                キャンセル
              </Button>
              <Button colorPalette="purple" onClick={saveImage} loading={busy === 'save-image'} loadingText="保存中">
                保存
              </Button>
            </Dialog.Footer>
          </Dialog.Content>
        </Dialog.Positioner>
      </Dialog.Root>

      <Dialog.Root open={profileOpen} onOpenChange={(details) => setProfileOpen(details.open)} size="xl">
        <Dialog.Backdrop bg="rgba(0,0,0,0.7)" />
        <Dialog.Positioner>
          <Dialog.Content
            bg="#1a202c"
            color="#f7fafc"
            borderWidth="1px"
            borderColor="rgba(255,255,255,0.12)"
            borderRadius="xl"
            maxH="90vh"
            overflowY="auto"
          >
            <Dialog.Header>
              <Dialog.Title fontSize="lg">
                {editingProfile ? `ラベル設定 ${editingProfile} を編集` : 'ラベル設定を追加'}
              </Dialog.Title>
            </Dialog.Header>
            <Dialog.CloseTrigger color="rgba(255,255,255,0.6)" />
            <Dialog.Body>
              <SimpleGrid columns={{ base: 1, md: 2 }} gap={4}>
                <Field.Root required>
                  <FieldLabel>名前</FieldLabel>
                  <Input style={inputInline}
                    id="profile-name"
                    placeholder="ubuntu-standard"
                    value={profileDraft.name}
                    disabled={editingProfile !== null}
                    onChange={(event) => setProfileDraft({ ...profileDraft, name: event.target.value })}
                    {...inputStyle}
                  />
                </Field.Root>
                <Field.Root required>
                  <FieldLabel>イメージ</FieldLabel>
                  <NativeSelect.Root>
                    <NativeSelect.Field
                      id="profile-image"
                      value={profileDraft.imageId}
                      onChange={(event) => setProfileDraft({ ...profileDraft, imageId: event.target.value })}
                      {...inputStyle}
                    >
                      {images.map((image) => (
                        <option key={image.id} value={image.id}>
                          {image.id} — {image.name}
                        </option>
                      ))}
                    </NativeSelect.Field>
                    <NativeSelect.Indicator />
                  </NativeSelect.Root>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>ブリッジ</FieldLabel>
                  <Input
                    id="profile-bridge"
                    placeholder="br0"
                    value={profileDraft.bridge}
                    onChange={(event) => setProfileDraft({ ...profileDraft, bridge: event.target.value })}
                    {...inputInline}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    このラベルの VM を接続する Linux ブリッジ。空欄なら `GAV_BRIDGE`（未設定なら
                    `GAV_NETWORK` の libvirt ネットワーク）を使います。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root gridColumn={{ md: 'span 2' }}>
                  <Checkbox.Root
                    checked={profileDraft.dhcp}
                    onCheckedChange={(details) =>
                      setProfileDraft({ ...profileDraft, dhcp: details.checked === true })
                    }
                  >
                    <Checkbox.HiddenInput />
                    <Checkbox.Control>
                      <Checkbox.Indicator />
                    </Checkbox.Control>
                    <Checkbox.Label color="#f7fafc">DHCP を使う（IP はネットワークから取得）</Checkbox.Label>
                  </Checkbox.Root>
                  <Field.HelperText color={faint} fontSize="xs">
                    IP アドレスは DHCP サーバから取得します。空欄の IP 設定はグローバル値
                    （`GAV_IP_*` / `GAV_DHCP`）を使います。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>IP CIDR</FieldLabel>
                  <Input
                    id="profile-ip-cidr"
                    placeholder="10.20.0.0/24"
                    value={profileDraft.ipCidr}
                    disabled={profileDraft.dhcp}
                    onChange={(event) => setProfileDraft({ ...profileDraft, ipCidr: event.target.value })}
                    {...inputInline}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    空欄なら GAV_IP_CIDR
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>IP レンジ</FieldLabel>
                  <Input
                    id="profile-ip-range"
                    placeholder="10.20.0.100-10.20.0.199"
                    value={profileDraft.ipRange}
                    disabled={profileDraft.dhcp}
                    onChange={(event) => setProfileDraft({ ...profileDraft, ipRange: event.target.value })}
                    {...inputInline}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    空欄なら GAV_IP_RANGE
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>ゲートウェイ</FieldLabel>
                  <Input
                    id="profile-ip-gateway"
                    placeholder="10.20.0.1"
                    value={profileDraft.ipGateway}
                    disabled={profileDraft.dhcp}
                    onChange={(event) => setProfileDraft({ ...profileDraft, ipGateway: event.target.value })}
                    {...inputInline}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    空欄なら GAV_IP_GATEWAY
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>DNS</FieldLabel>
                  <Input
                    id="profile-ip-dns"
                    placeholder="10.20.0.53"
                    value={profileDraft.ipDns}
                    disabled={profileDraft.dhcp}
                    onChange={(event) => setProfileDraft({ ...profileDraft, ipDns: event.target.value })}
                    {...inputInline}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    カンマ区切り。空欄ならゲートウェイ / GAV_IP_DNS
                  </Field.HelperText>
                </Field.Root>
                <Field.Root required gridColumn={{ md: 'span 2' }}>
                  <FieldLabel>Gitea ラベル</FieldLabel>
                  <Input style={inputInline}
                    id="profile-labels"
                    placeholder="ubuntu-24.04, linux"
                    value={profileDraft.labels}
                    onChange={(event) => setProfileDraft({ ...profileDraft, labels: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    カンマ区切り。`ubuntu-24.04` は自動的に `ubuntu-24.04:host`（host モード）になります。
                    `:docker://` は未対応です。
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>vCPU</FieldLabel>
                  <Input style={inputInline}
                    id="profile-vcpus"
                    type="number"
                    min={0}
                    value={profileDraft.vcpus}
                    onChange={(event) => setProfileDraft({ ...profileDraft, vcpus: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    0 でイメージ（osinfo）の既定値
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>メモリ（MiB）</FieldLabel>
                  <Input style={inputInline}
                    id="profile-memory"
                    type="number"
                    min={0}
                    value={profileDraft.memoryMb}
                    onChange={(event) => setProfileDraft({ ...profileDraft, memoryMb: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    0 で osinfo の推奨値
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>ディスク（GiB）</FieldLabel>
                  <Input style={inputInline}
                    id="profile-disk"
                    type="number"
                    min={0}
                    value={profileDraft.diskGb}
                    onChange={(event) => setProfileDraft({ ...profileDraft, diskGb: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    0 で osinfo の推奨値
                  </Field.HelperText>
                </Field.Root>
                <Field.Root>
                  <FieldLabel>プールサイズ</FieldLabel>
                  <Input style={inputInline}
                    id="profile-pool"
                    type="number"
                    min={0}
                    value={profileDraft.poolSize}
                    onChange={(event) => setProfileDraft({ ...profileDraft, poolSize: event.target.value })}
                    {...inputStyle}
                  />
                  <Field.HelperText color={faint} fontSize="xs">
                    on-demand: 同時実行の上限 / pool: 維持する台数（0 は無制限・上限なし）
                  </Field.HelperText>
                </Field.Root>
              </SimpleGrid>
            </Dialog.Body>
            <Dialog.Footer>
              <Button variant="ghost" color="#f7fafc" mr={3} onClick={() => setProfileOpen(false)}>
                キャンセル
              </Button>
              <Button colorPalette="purple" onClick={saveProfile} loading={busy === 'save-profile'} loadingText="保存中">
                保存
              </Button>
            </Dialog.Footer>
          </Dialog.Content>
        </Dialog.Positioner>
      </Dialog.Root>

      {notice ? (
        <Box
          position="fixed"
          right={6}
          bottom={6}
          zIndex={2000}
          maxW="420px"
          bg="#1a202c"
          borderWidth="1px"
          borderColor="rgba(255,255,255,0.14)"
          borderLeftWidth="4px"
          borderLeftColor={notice.type === 'error' ? '#fc8181' : notice.type === 'warning' ? '#f6ad55' : '#68d391'}
          borderRadius="lg"
          px={4}
          py={3}
          boxShadow="0 10px 30px rgba(0,0,0,0.4)"
        >
          <Text fontWeight="semibold" fontSize="sm">
            {notice.title}
          </Text>
          {notice.description ? (
            <Text fontSize="xs" color={muted} mt={1} wordBreak="break-word">
              {notice.description}
            </Text>
          ) : null}
        </Box>
      ) : null}
    </Box>
  );
}
