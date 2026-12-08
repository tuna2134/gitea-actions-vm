'use client';

import {
  Alert,
  AlertDescription,
  AlertIcon,
  AlertTitle,
  Badge,
  Box,
  Button,
  Card,
  CardBody,
  CardHeader,
  Code,
  Container,
  Flex,
  FormControl,
  FormHelperText,
  FormLabel,
  Heading,
  HStack,
  Input,
  Modal,
  ModalBody,
  ModalCloseButton,
  ModalContent,
  ModalFooter,
  ModalHeader,
  ModalOverlay,
  Select,
  SimpleGrid,
  Spinner,
  Stat,
  StatHelpText,
  StatLabel,
  StatNumber,
  Tab,
  TabList,
  TabPanel,
  TabPanels,
  Table,
  TableContainer,
  Tabs,
  Tbody,
  Td,
  Text,
  Th,
  Thead,
  Tr,
  useDisclosure,
  useToast,
} from '@chakra-ui/react';
import { useCallback, useEffect, useState } from 'react';

const API_BASE = (process.env.NEXT_PUBLIC_API_BASE ?? '').replace(/\/$/, '');
const TOKEN_KEY = 'gav.apiToken';

type Image = {
  id: string;
  name: string;
  path: string;
  osId: string;
  arch: string;
  packages: string[];
};

type Profile = {
  name: string;
  labels: string[];
  imageId: string;
  vcpus: number;
  memoryMb: number;
  diskGb: number;
  poolSize: number;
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
  };
  storage: { pool: string; dir: string };
  controller: { reconcileInterval: string; maxLifetime: string; shutdownGrace: string };
};

type QueueEntry = {
  position: number;
  jobId: number;
  runId?: number;
  repo?: string;
  labels: string[];
  waitingSeconds: number;
};

type VmInstance = {
  name: string;
  state: string;
  ip: string;
  mac: string;
  prefixLen: number;
  gateway: string;
  osId: string;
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
  osId: string;
  arch: string;
  packages: string;
};

type ProfileDraft = {
  name: string;
  labels: string;
  imageId: string;
  vcpus: string;
  memoryMb: string;
  diskGb: string;
  poolSize: string;
};

const emptyImageDraft = (): ImageDraft => ({
  id: '',
  name: '',
  path: '',
  osId: '',
  arch: 'x86_64',
  packages: '',
});
const emptyProfileDraft = (): ProfileDraft => ({
  name: '',
  labels: '',
  imageId: '',
  vcpus: '0',
  memoryMb: '0',
  diskGb: '0',
  poolSize: '1',
});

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

function stateScheme(state: string): string {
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

function StatCard({ label, value, help }: { label: string; value: React.ReactNode; help?: string }) {
  return (
    <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
      <CardBody>
        <Stat>
          <StatLabel color="whiteAlpha.500" fontSize="xs" textTransform="uppercase" letterSpacing="wide">
            {label}
          </StatLabel>
          <StatNumber fontSize="2xl" mt={1}>
            {value}
          </StatNumber>
          {help ? <StatHelpText mb={0}>{help}</StatHelpText> : null}
        </Stat>
      </CardBody>
    </Card>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <Box>
      <Text fontSize="xs" color="whiteAlpha.500" textTransform="uppercase" letterSpacing="wide">
        {label}
      </Text>
      <Box mt={1} fontSize="sm" color="whiteAlpha.900">
        {children}
      </Box>
    </Box>
  );
}

function Mono({ children }: { children: React.ReactNode }) {
  return (
    <Code bg="whiteAlpha.200" color="whiteAlpha.900" px={1.5} py={0.5} borderRadius="md" fontSize="xs" wordBreak="break-all">
      {children}
    </Code>
  );
}

function Labels({ labels }: { labels: string[] }) {
  if (!labels.length) return <Text color="whiteAlpha.500">—</Text>;
  return (
    <HStack spacing={1} wrap="wrap">
      {labels.map((label) => (
        <Badge key={label} colorScheme="purple" variant="subtle">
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

export default function Page() {
  const toast = useToast();
  const tokenModal = useDisclosure();
  const imageModal = useDisclosure();
  const profileModal = useDisclosure();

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
  const [webhookURL, setWebhookURL] = useState('');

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
      if (err instanceof ApiError && err.status === 401) tokenModal.onOpen();
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, [token, tokenModal.onOpen]);

  useEffect(() => {
    void refresh();
    const id = window.setInterval(() => void refresh(), 5000);
    return () => window.clearInterval(id);
  }, [refresh]);

  useEffect(() => {
    setWebhookURL(`${window.location.origin}/api/v1/gitea/webhook`);
  }, []);

  useEffect(() => {
    if (overview) {
      setSettingsDraft({ mode: overview.mode, maxVms: String(overview.maxVms) });
    }
  }, [overview?.mode, overview?.maxVms]);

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

  const saveToken = () => {
    const value = tokenDraft.trim();
    if (value) window.localStorage.setItem(TOKEN_KEY, value);
    else window.localStorage.removeItem(TOKEN_KEY);
    setToken(value);
    tokenModal.onClose();
    toast({ title: value ? 'API トークンを保存しました' : 'API トークンをクリアしました', status: 'success', duration: 2500 });
  };

  const saveSettings = () => {
    const maxVms = Number.parseInt(settingsDraft.maxVms, 10);
    if (!Number.isFinite(maxVms) || maxVms < 0) {
      toast({ title: '最大 VM 数は 0 以上の整数で指定してください', status: 'warning', duration: 3000 });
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

  const runAction = async (key: string, action: () => Promise<unknown>, title: string, onSuccess?: () => void) => {
    setBusy(key);
    try {
      await action();
      onSuccess?.();
      toast({ title, status: 'success', duration: 3000, isClosable: true, position: 'bottom-right' });
      await refresh();
    } catch (err) {
      toast({
        title: '操作に失敗しました',
        description: err instanceof Error ? err.message : String(err),
        status: 'error',
        duration: 8000,
        isClosable: true,
        position: 'bottom-right',
      });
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
    imageModal.onOpen();
  };

  const openEditImage = (image: Image) => {
    setEditingImage(image.id);
    setImageDraft({
      id: image.id,
      name: image.name,
      path: image.path,
      osId: image.osId,
      arch: image.arch || 'x86_64',
      packages: (image.packages ?? []).join(', '),
    });
    imageModal.onOpen();
  };

  const saveImage = () => {
    const id = imageDraft.id.trim();
    const path = imageDraft.path.trim();
    const osId = imageDraft.osId.trim();
    if (!id || !path || !osId) {
      toast({ title: 'ID・パス・OS ID は必須です', status: 'warning', duration: 3000 });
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
            osId,
            arch: imageDraft.arch,
            ...(packages.length ? { packages } : {}),
          }),
        }),
      editingImage ? 'イメージを更新しました' : 'イメージを追加しました',
      imageModal.onClose,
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
    profileModal.onOpen();
  };

  const openEditProfile = (profile: Profile) => {
    setEditingProfile(profile.name);
    setProfileDraft({
      name: profile.name,
      labels: (profile.labels ?? []).join(', '),
      imageId: profile.imageId,
      vcpus: String(profile.vcpus ?? 0),
      memoryMb: String(profile.memoryMb ?? 0),
      diskGb: String(profile.diskGb ?? 0),
      poolSize: String(profile.poolSize ?? 0),
    });
    profileModal.onOpen();
  };

  const saveProfile = () => {
    const name = profileDraft.name.trim();
    const imageId = profileDraft.imageId;
    if (!name || !imageId) {
      toast({ title: '名前とイメージは必須です', status: 'warning', duration: 3000 });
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
            vcpus: number(profileDraft.vcpus),
            memoryMb: number(profileDraft.memoryMb),
            diskGb: number(profileDraft.diskGb),
            poolSize: number(profileDraft.poolSize),
          }),
        }),
      editingProfile ? 'ラベル設定を更新しました' : 'ラベル設定を追加しました',
      profileModal.onClose,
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

  return (
    <Box minH="100vh" bg="gray.900" color="whiteAlpha.900">
      <Box bgGradient="linear(to-r, purple.900, blue.900)" borderBottomWidth="1px" borderColor="whiteAlpha.200">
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
              <Text color="whiteAlpha.700" mt={1}>
                イメージとラベル別リソースを管理する Gitea Actions ランナー VM コンソール
              </Text>
            </Box>
            <HStack spacing={2}>
              <Button size="sm" variant="outline" colorScheme="whiteAlpha" onClick={() => void refresh()}>
                更新
              </Button>
              <Button size="sm" variant="ghost" colorScheme="whiteAlpha" onClick={tokenModal.onOpen}>
                API トークン
              </Button>
            </HStack>
          </Flex>
        </Container>
      </Box>

      <Container maxW="7xl" py={8}>
        {error ? (
          <Alert status="error" mb={6} borderRadius="lg" bg="red.900">
            <AlertIcon />
            <Box>
              <AlertTitle>管理 API に接続できません</AlertTitle>
              <AlertDescription fontSize="sm">
                {error} — <Code>gitea-actions-vm serve</Code> が動作しているか、API の URL を確認してください。
              </AlertDescription>
            </Box>
          </Alert>
        ) : null}

        {loading && !overview ? (
          <Flex justify="center" py={24}>
            <Spinner size="xl" color="purple.300" thickness="3px" />
          </Flex>
        ) : null}

        {overview ? (
          <Tabs colorScheme="purple" variant="enclosed">
            <TabList borderColor="whiteAlpha.200">
              <Tab _selected={{ bg: 'whiteAlpha.100', borderColor: 'whiteAlpha.200' }}>概要</Tab>
              <Tab _selected={{ bg: 'whiteAlpha.100', borderColor: 'whiteAlpha.200' }}>ランナー VM</Tab>
              <Tab _selected={{ bg: 'whiteAlpha.100', borderColor: 'whiteAlpha.200' }}>イメージ</Tab>
              <Tab _selected={{ bg: 'whiteAlpha.100', borderColor: 'whiteAlpha.200' }}>ラベル設定</Tab>
            </TabList>

            <TabPanels>
              <TabPanel px={0} pt={6}>
                <SimpleGrid columns={{ base: 1, md: 2, lg: 5 }} spacing={4} mb={6}>
                  <StatCard
                    label="最大 VM 数"
                    value={overview.maxVms > 0 ? overview.maxVms : '∞'}
                    help={overview.mode === 'on-demand' ? 'オンデマンド（ジョブごとに作成）' : '常時プール'}
                  />
                  <StatCard
                    label="VM の状態"
                    value={running}
                    help={stopped > 0 ? `${stopped} 台が停止中（回収待ち）` : 'すべて稼働中'}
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

                <SimpleGrid columns={{ base: 1, xl: 2 }} spacing={6}>
                  <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                    <CardHeader pb={2}>
                      <Heading size="md">ネットワークと IP</Heading>
                      <Text fontSize="sm" color="whiteAlpha.600">
                        cloud-init が各 VM に静的設定します。
                      </Text>
                    </CardHeader>
                    <CardBody pt={2}>
                      <SimpleGrid columns={{ base: 1, md: 2 }} spacing={4}>
                        <Field label="接続先">
                          <Mono>
                            {overview.network.mode === 'bridge'
                              ? `bridge ${overview.network.bridge}`
                              : `network ${overview.network.network}`}
                          </Mono>
                        </Field>
                        <Field label="サブネット">
                          <Mono>{overview.ip.cidr}</Mono>
                        </Field>
                        <Field label="IP レンジ">
                          <Mono>{overview.ip.range}</Mono>
                        </Field>
                        <Field label="ゲートウェイ">
                          <Mono>{overview.ip.gateway}</Mono>
                        </Field>
                        <Field label="DNS">
                          <Mono>{dns.length ? dns.join(', ') : '—'}</Mono>
                        </Field>
                        <Field label="MAC プレフィックス">
                          <Mono>{overview.ip.macPrefix}</Mono>
                        </Field>
                      </SimpleGrid>
                    </CardBody>
                  </Card>

                  <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                    <CardHeader pb={2}>
                      <Heading size="md">ランナーとコントローラ</Heading>
                      <Text fontSize="sm" color="whiteAlpha.600">
                        1 ジョブごとに VM を作成・削除します。
                      </Text>
                    </CardHeader>
                    <CardBody pt={2}>
                      <SimpleGrid columns={{ base: 1, md: 2 }} spacing={4}>
                        <Field label="Gitea">
                          {overview.gitea.configured ? (
                            <Mono>{overview.gitea.url}</Mono>
                          ) : (
                            <Badge colorScheme="orange" variant="subtle">
                              未設定
                            </Badge>
                          )}
                        </Field>
                        <Field label="ランナー">
                          <HStack spacing={2} wrap="wrap">
                            <Badge variant="subtle">{overview.gitea.runnerVersion}</Badge>
                            <Badge colorScheme={overview.gitea.ephemeral ? 'green' : 'gray'} variant="subtle">
                              {overview.gitea.ephemeral ? 'ephemeral' : 'persistent'}
                            </Badge>
                            <Badge colorScheme={overview.gitea.sudo ? 'orange' : 'green'} variant="subtle">
                              sudo {overview.gitea.sudo ? 'on' : 'off'}
                            </Badge>
                          </HStack>
                        </Field>
                        <Field label="カタログ">
                          <Mono>{overview.catalogFile}</Mono>
                        </Field>
                        <Field label="ライフサイクル">
                          <Text fontSize="sm">
                            reconcile {overview.controller.reconcileInterval} / 最大 {overview.controller.maxLifetime}
                          </Text>
                        </Field>
                        <Field label="ストレージプール">
                          <Mono>{overview.storage.pool}</Mono>
                        </Field>
                        <Field label="コントローラ">
                          <Text fontSize="sm">
                            稼働 {formatUptime(overview.uptimeSeconds)} / v{overview.version}
                          </Text>
                        </Field>
                      </SimpleGrid>
                    </CardBody>
                  </Card>
                </SimpleGrid>

                <Card mt={6} bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                  <CardHeader pb={2}>
                    <Heading size="md">スケジューリング</Heading>
                    <Text fontSize="sm" color="whiteAlpha.600">
                      ジョブ開始時に VM を作るか、常時プールを維持するか、および最大 VM 数を設定します。
                    </Text>
                  </CardHeader>
                  <CardBody pt={2}>
                    <SimpleGrid columns={{ base: 1, md: 3 }} spacing={4}>
                      <FormControl>
                        <FormLabel fontSize="sm">モード</FormLabel>
                        <Select
                          id="settings-mode"
                          value={settingsDraft.mode}
                          onChange={(event) => setSettingsDraft({ ...settingsDraft, mode: event.target.value })}
                        >
                          <option value="on-demand">on-demand（ジョブ開始時に作成・完了で削除）</option>
                          <option value="pool">pool（常時 poolSize 台を維持）</option>
                        </Select>
                      </FormControl>
                      <FormControl>
                        <FormLabel fontSize="sm">最大 VM 数</FormLabel>
                        <Input
                          id="settings-max-vms"
                          type="number"
                          min={0}
                          value={settingsDraft.maxVms}
                          onChange={(event) => setSettingsDraft({ ...settingsDraft, maxVms: event.target.value })}
                        />
                        <FormHelperText>0 で無制限。全プロファイル合計の上限です。</FormHelperText>
                      </FormControl>
                      <FormControl>
                        <FormLabel fontSize="sm">Gitea Webhook URL</FormLabel>
                        <Input isReadOnly value={webhookURL} />
                        <FormHelperText>
                          {overview.webhookConfigured
                            ? '署名シークレット設定済み（workflow_job）'
                            : 'GAV_GITEA_WEBHOOK_SECRET が未設定です（署名検証なし）'}
                        </FormHelperText>
                      </FormControl>
                    </SimpleGrid>
                    <Flex justify="flex-end" mt={4}>
                      <Button size="sm" colorScheme="purple" onClick={saveSettings} isLoading={busy === 'save-settings'}>
                        設定を保存
                      </Button>
                    </Flex>
                  </CardBody>
                </Card>
              </TabPanel>

              <TabPanel px={0} pt={6}>
                <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                  <CardHeader>
                    <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                      <Box>
                        <Heading size="md">ランナー VM</Heading>
                        <Text fontSize="sm" color="whiteAlpha.600">
                          プロファイル（ラベル）ごとに VM を維持し、1 ジョブ終了後に自動で入れ替えます。
                          {overview.queued > 0 ? ` 待機中: ${overview.queued} ジョブ` : ''}
                        </Text>
                      </Box>
                      <HStack>
                        <Select
                          size="sm"
                          maxW="220px"
                          value={selectedProfile}
                          onChange={(event) => setSelectedProfile(event.target.value)}
                          bg="whiteAlpha.100"
                          borderColor="whiteAlpha.200"
                          isDisabled={!profiles.length}
                        >
                          {profiles.map((profile) => (
                            <option key={profile.name} value={profile.name}>
                              {profile.name} ({(profile.labels ?? []).join(', ') || 'idle'})
                            </option>
                          ))}
                        </Select>
                        <Button
                          size="sm"
                          colorScheme="purple"
                          onClick={createVm}
                          isDisabled={!profiles.length}
                          isLoading={busy === 'create'}
                          loadingText="作成中"
                        >
                          VM を作成
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={reconcile}
                          isLoading={busy === 'reconcile'}
                          loadingText="実行中"
                        >
                          Reconcile
                        </Button>
                      </HStack>
                    </Flex>
                  </CardHeader>
                  <CardBody pt={0}>
                    <TableContainer>
                      <Table size="sm" variant="simple">
                        <Thead>
                          <Tr>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">名前</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">プロファイル</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ジョブ</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">状態</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">IP</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ラベル</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">リソース</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" isNumeric>経過</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" />
                          </Tr>
                        </Thead>
                        <Tbody>
                          {instances.map((inst) => (
                            <Tr key={inst.name}>
                              <Td borderColor="whiteAlpha.100">
                                <Text fontWeight="semibold">{inst.name}</Text>
                                <Text fontSize="xs" color="whiteAlpha.500">
                                  {inst.osId} / {inst.imageId}
                                </Text>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Mono>{inst.profile || 'default'}</Mono>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Text fontSize="xs">
                                  {inst.jobId ? `#${inst.jobId}` : '—'}
                                </Text>
                                {inst.repo ? (
                                  <Text fontSize="xs" color="whiteAlpha.500">
                                    {inst.repo}
                                  </Text>
                                ) : null}
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Badge colorScheme={stateScheme(inst.state)} variant="subtle">
                                  {inst.state}
                                </Badge>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Mono>{inst.ip}</Mono>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Labels labels={inst.labels ?? []} />
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Text fontSize="xs" color="whiteAlpha.700">
                                  {inst.vcpus} vCPU / {inst.memoryMb} MiB / {inst.diskGb} GiB
                                </Text>
                              </Td>
                              <Td borderColor="whiteAlpha.100" isNumeric>
                                {formatAge(inst.ageSeconds)}
                              </Td>
                              <Td borderColor="whiteAlpha.100" textAlign="right">
                                <Button
                                  size="xs"
                                  colorScheme="red"
                                  variant="ghost"
                                  onClick={() => destroyVm(inst.name)}
                                  isLoading={busy === `destroy:${inst.name}`}
                                >
                                  削除
                                </Button>
                              </Td>
                            </Tr>
                          ))}
                        </Tbody>
                      </Table>
                    </TableContainer>
                    {instances.length === 0 ? (
                      <Box textAlign="center" py={12} color="whiteAlpha.500">
                        <Text>管理下の VM はありません。</Text>
                        <Text fontSize="sm" mt={1}>
                          {overview.mode === 'on-demand'
                            ? 'ジョブが queued になると Gitea webhook 経由で VM が作成されます。'
                            : '「VM を作成」で 1 台起動するか、プロファイルのプールサイズを設定して Reconcile してください。'}
                        </Text>
                      </Box>
                    ) : null}
                  </CardBody>
                </Card>

                {overview.queue.length > 0 ? (
                  <Card mt={6} bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                    <CardHeader pb={2}>
                      <Heading size="md">待機キュー</Heading>
                      <Text fontSize="sm" color="whiteAlpha.600">
                        最大 VM 数に達したため、空きが出るまで順番に待っています（先入れ先出し）。
                      </Text>
                    </CardHeader>
                    <CardBody pt={0}>
                      <TableContainer>
                        <Table size="sm" variant="simple">
                          <Thead>
                            <Tr>
                              <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" isNumeric>順番</Th>
                              <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ジョブ</Th>
                              <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">リポジトリ</Th>
                              <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ラベル</Th>
                              <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" isNumeric>待機時間</Th>
                            </Tr>
                          </Thead>
                          <Tbody>
                            {overview.queue.map((job) => (
                              <Tr key={job.jobId}>
                                <Td borderColor="whiteAlpha.100" isNumeric>{job.position}</Td>
                                <Td borderColor="whiteAlpha.100">
                                  <Text fontSize="xs">#{job.jobId}</Text>
                                </Td>
                                <Td borderColor="whiteAlpha.100">
                                  <Text fontSize="xs" color="whiteAlpha.700">{job.repo || '—'}</Text>
                                </Td>
                                <Td borderColor="whiteAlpha.100"><Labels labels={job.labels ?? []} /></Td>
                                <Td borderColor="whiteAlpha.100" isNumeric>{formatAge(job.waitingSeconds)}</Td>
                              </Tr>
                            ))}
                          </Tbody>
                        </Table>
                      </TableContainer>
                    </CardBody>
                  </Card>
                ) : null}
              </TabPanel>

              <TabPanel px={0} pt={6}>
                <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                  <CardHeader>
                    <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                      <Box>
                        <Heading size="md">イメージ</Heading>
                        <Text fontSize="sm" color="whiteAlpha.600">
                          ホスト上の qcow2 cloud image を登録します。ラベル設定から参照します。
                        </Text>
                      </Box>
                      <Button size="sm" colorScheme="purple" onClick={openAddImage}>
                        イメージを追加
                      </Button>
                    </Flex>
                  </CardHeader>
                  <CardBody pt={0}>
                    <TableContainer>
                      <Table size="sm" variant="simple">
                        <Thead>
                          <Tr>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ID</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">表示名</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">パス</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">OS / Arch</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">追加パッケージ</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" />
                          </Tr>
                        </Thead>
                        <Tbody>
                          {images.map((image) => (
                            <Tr key={image.id}>
                              <Td borderColor="whiteAlpha.100">
                                <Mono>{image.id}</Mono>
                              </Td>
                              <Td borderColor="whiteAlpha.100">{image.name}</Td>
                              <Td borderColor="whiteAlpha.100">
                                <Mono>{image.path}</Mono>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                {image.osId} / {image.arch}
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                {(image.packages ?? []).length ? (
                                  <Labels labels={image.packages ?? []} />
                                ) : (
                                  <Text fontSize="xs" color="whiteAlpha.500">
                                    既定（GAV_CLOUD_INIT_PACKAGES）
                                  </Text>
                                )}
                              </Td>
                              <Td borderColor="whiteAlpha.100" textAlign="right">
                                <HStack justify="flex-end" spacing={1}>
                                  <Button size="xs" variant="ghost" onClick={() => openEditImage(image)}>
                                    編集
                                  </Button>
                                  <Button
                                    size="xs"
                                    colorScheme="red"
                                    variant="ghost"
                                    onClick={() => deleteImage(image)}
                                    isLoading={busy === `delete-image:${image.id}`}
                                  >
                                    削除
                                  </Button>
                                </HStack>
                              </Td>
                            </Tr>
                          ))}
                        </Tbody>
                      </Table>
                    </TableContainer>
                    {images.length === 0 ? (
                      <Box textAlign="center" py={12} color="whiteAlpha.500">
                        <Text>イメージがありません。「イメージを追加」から qcow2 を登録してください。</Text>
                      </Box>
                    ) : null}
                  </CardBody>
                </Card>
              </TabPanel>

              <TabPanel px={0} pt={6}>
                <Card bg="whiteAlpha.50" borderWidth="1px" borderColor="whiteAlpha.100" borderRadius="xl">
                  <CardHeader>
                    <Flex justify="space-between" align="center" wrap="wrap" gap={3}>
                      <Box>
                        <Heading size="md">ラベル設定（プロファイル）</Heading>
                        <Text fontSize="sm" color="whiteAlpha.600">
                          Gitea の runs-on ラベルごとに、イメージと vCPU・メモリ・ディスク・プールサイズを設定します。
                        </Text>
                      </Box>
                      <Button size="sm" colorScheme="purple" onClick={openAddProfile} isDisabled={!images.length}>
                        ラベル設定を追加
                      </Button>
                    </Flex>
                  </CardHeader>
                  <CardBody pt={0}>
                    <TableContainer>
                      <Table size="sm" variant="simple">
                        <Thead>
                          <Tr>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">名前</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">ラベル</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">イメージ</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100">リソース</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" isNumeric>プール</Th>
                            <Th color="whiteAlpha.500" borderColor="whiteAlpha.100" />
                          </Tr>
                        </Thead>
                        <Tbody>
                          {profiles.map((profile) => (
                            <Tr key={profile.name}>
                              <Td borderColor="whiteAlpha.100">
                                <Text fontWeight="semibold">{profile.name}</Text>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Labels labels={profile.labels ?? []} />
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <Mono>{profile.imageId}</Mono>
                              </Td>
                              <Td borderColor="whiteAlpha.100">
                                <ResourceSummary
                                  vcpus={profile.vcpus}
                                  memoryMb={profile.memoryMb}
                                  diskGb={profile.diskGb}
                                />
                              </Td>
                              <Td borderColor="whiteAlpha.100" isNumeric>
                                {profile.poolSize}
                              </Td>
                              <Td borderColor="whiteAlpha.100" textAlign="right">
                                <HStack justify="flex-end" spacing={1}>
                                  <Button size="xs" variant="ghost" onClick={() => openEditProfile(profile)}>
                                    編集
                                  </Button>
                                  <Button
                                    size="xs"
                                    colorScheme="red"
                                    variant="ghost"
                                    onClick={() => deleteProfile(profile)}
                                    isLoading={busy === `delete-profile:${profile.name}`}
                                  >
                                    削除
                                  </Button>
                                </HStack>
                              </Td>
                            </Tr>
                          ))}
                        </Tbody>
                      </Table>
                    </TableContainer>
                    {profiles.length === 0 ? (
                      <Box textAlign="center" py={12} color="whiteAlpha.500">
                        <Text>ラベル設定がありません。</Text>
                        <Text fontSize="sm" mt={1}>
                          イメージを追加してから、ラベルとリソースを設定してください。
                        </Text>
                      </Box>
                    ) : null}
                  </CardBody>
                </Card>
              </TabPanel>
            </TabPanels>
          </Tabs>
        ) : null}

        {overview ? (
          <Flex mt={6} justify="space-between" wrap="wrap" gap={2} color="whiteAlpha.400" fontSize="xs">
            <Text>API: {API_BASE || 'same origin'} / 5 秒ごとに自動更新</Text>
            <Text>{updatedAt ? `最終更新 ${updatedAt.toLocaleTimeString('ja-JP')}` : '未更新'}</Text>
          </Flex>
        ) : null}
      </Container>

      <Modal isOpen={tokenModal.isOpen} onClose={tokenModal.onClose} isCentered>
        <ModalOverlay />
        <ModalContent bg="gray.800">
          <ModalHeader>管理 API トークン</ModalHeader>
          <ModalCloseButton />
          <ModalBody>
            <Text fontSize="sm" color="whiteAlpha.600" mb={3}>
              サーバで <Code>GAV_HTTP_TOKEN</Code> を設定した場合に入力してください。ブラウザの localStorage
              に保存されます。
            </Text>
            <Input
              type="password"
              placeholder="トークン"
              value={tokenDraft}
              onChange={(event) => setTokenDraft(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter') saveToken();
              }}
              autoFocus
            />
          </ModalBody>
          <ModalFooter>
            <Button
              variant="ghost"
              mr={3}
              onClick={() => {
                window.localStorage.removeItem(TOKEN_KEY);
                setToken('');
                setTokenDraft('');
                tokenModal.onClose();
              }}
            >
              クリア
            </Button>
            <Button colorScheme="purple" onClick={saveToken}>
              保存
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>

      <Modal isOpen={imageModal.isOpen} onClose={imageModal.onClose} size="xl">
        <ModalOverlay />
        <ModalContent bg="gray.800">
          <ModalHeader>{editingImage ? `イメージ ${editingImage} を編集` : 'イメージを追加'}</ModalHeader>
          <ModalCloseButton />
          <ModalBody>
            <SimpleGrid columns={{ base: 1, md: 2 }} spacing={4}>
              <FormControl isRequired>
                <FormLabel fontSize="sm">ID</FormLabel>
                <Input
                  id="image-id"
                  placeholder="debian12"
                  value={imageDraft.id}
                  isDisabled={editingImage !== null}
                  onChange={(event) => setImageDraft({ ...imageDraft, id: event.target.value })}
                />
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">表示名</FormLabel>
                <Input
                  id="image-name"
                  placeholder="Debian 12"
                  value={imageDraft.name}
                  onChange={(event) => setImageDraft({ ...imageDraft, name: event.target.value })}
                />
              </FormControl>
              <FormControl isRequired gridColumn={{ md: 'span 2' }}>
                <FormLabel fontSize="sm">qcow2 ファイルのパス</FormLabel>
                <Input
                  id="image-path"
                  placeholder="/var/lib/libvirt/images/debian-12-genericcloud-amd64.qcow2"
                  value={imageDraft.path}
                  onChange={(event) => setImageDraft({ ...imageDraft, path: event.target.value })}
                />
                <FormHelperText>コントローラ（ホスト）から読める絶対パス。qcow2 のみ対応します。</FormHelperText>
              </FormControl>
              <FormControl isRequired>
                <FormLabel fontSize="sm">OS ID（osinfo short-id）</FormLabel>
                <Input
                  id="image-osid"
                  placeholder="debian12"
                  value={imageDraft.osId}
                  onChange={(event) => setImageDraft({ ...imageDraft, osId: event.target.value })}
                />
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">アーキテクチャ</FormLabel>
                <Select
                  id="image-arch"
                  value={imageDraft.arch}
                  onChange={(event) => setImageDraft({ ...imageDraft, arch: event.target.value })}
                >
                  <option value="x86_64">x86_64</option>
                  <option value="aarch64">aarch64</option>
                </Select>
              </FormControl>
              <FormControl gridColumn={{ md: 'span 2' }}>
                <FormLabel fontSize="sm">追加パッケージ（ライブラリ）</FormLabel>
                <Input
                  id="image-packages"
                  placeholder="git, nodejs, jq"
                  value={imageDraft.packages}
                  onChange={(event) => setImageDraft({ ...imageDraft, packages: event.target.value })}
                />
                <FormHelperText>
                  カンマ区切り。OS ごとにパッケージ名が異なる場合に指定します
                  （例: Debian/Ubuntu は `libvirt-dev`、RHEL/Fedora は `libvirt-devel`、
                  `libssl-dev` / `openssl-devel` など）。空欄なら
                  `GAV_CLOUD_INIT_PACKAGES` の既定値（git, nodejs）を使います。
                </FormHelperText>
              </FormControl>
            </SimpleGrid>
          </ModalBody>
          <ModalFooter>
            <Button variant="ghost" mr={3} onClick={imageModal.onClose}>
              キャンセル
            </Button>
            <Button colorScheme="purple" onClick={saveImage} isLoading={busy === 'save-image'}>
              保存
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>

      <Modal isOpen={profileModal.isOpen} onClose={profileModal.onClose} size="xl">
        <ModalOverlay />
        <ModalContent bg="gray.800">
          <ModalHeader>{editingProfile ? `ラベル設定 ${editingProfile} を編集` : 'ラベル設定を追加'}</ModalHeader>
          <ModalCloseButton />
          <ModalBody>
            <SimpleGrid columns={{ base: 1, md: 2 }} spacing={4}>
              <FormControl isRequired>
                <FormLabel fontSize="sm">名前</FormLabel>
                <Input
                  id="profile-name"
                  placeholder="ubuntu-standard"
                  value={profileDraft.name}
                  isDisabled={editingProfile !== null}
                  onChange={(event) => setProfileDraft({ ...profileDraft, name: event.target.value })}
                />
              </FormControl>
              <FormControl isRequired>
                <FormLabel fontSize="sm">イメージ</FormLabel>
                <Select
                  id="profile-image"
                  value={profileDraft.imageId}
                  onChange={(event) => setProfileDraft({ ...profileDraft, imageId: event.target.value })}
                >
                  {images.map((image) => (
                    <option key={image.id} value={image.id}>
                      {image.id} — {image.name}
                    </option>
                  ))}
                </Select>
              </FormControl>
              <FormControl isRequired gridColumn={{ md: 'span 2' }}>
                <FormLabel fontSize="sm">Gitea ラベル</FormLabel>
                <Input
                  id="profile-labels"
                  placeholder="ubuntu-24.04, linux"
                  value={profileDraft.labels}
                  onChange={(event) => setProfileDraft({ ...profileDraft, labels: event.target.value })}
                />
                <FormHelperText>
                  カンマ区切り。`ubuntu-24.04` は自動的に `ubuntu-24.04:host`（host モード）になります。
                  `:docker://` は未対応です。
                </FormHelperText>
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">vCPU</FormLabel>
                <Input
                  id="profile-vcpus"
                  type="number"
                  min={0}
                  value={profileDraft.vcpus}
                  onChange={(event) => setProfileDraft({ ...profileDraft, vcpus: event.target.value })}
                />
                <FormHelperText>0 でイメージ（osinfo）の既定値</FormHelperText>
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">メモリ（MiB）</FormLabel>
                <Input
                  id="profile-memory"
                  type="number"
                  min={0}
                  value={profileDraft.memoryMb}
                  onChange={(event) => setProfileDraft({ ...profileDraft, memoryMb: event.target.value })}
                />
                <FormHelperText>0 で osinfo の推奨値</FormHelperText>
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">ディスク（GiB）</FormLabel>
                <Input
                  id="profile-disk"
                  type="number"
                  min={0}
                  value={profileDraft.diskGb}
                  onChange={(event) => setProfileDraft({ ...profileDraft, diskGb: event.target.value })}
                />
                <FormHelperText>0 で osinfo の推奨値</FormHelperText>
              </FormControl>
              <FormControl>
                <FormLabel fontSize="sm">プールサイズ</FormLabel>
                <Input
                  id="profile-pool"
                  type="number"
                  min={0}
                  value={profileDraft.poolSize}
                  onChange={(event) => setProfileDraft({ ...profileDraft, poolSize: event.target.value })}
                />
                <FormHelperText>
                  on-demand: 同時実行の上限 / pool: 維持する台数（0 は無制限・上限なし）
                </FormHelperText>
              </FormControl>
            </SimpleGrid>
          </ModalBody>
          <ModalFooter>
            <Button variant="ghost" mr={3} onClick={profileModal.onClose}>
              キャンセル
            </Button>
            <Button colorScheme="purple" onClick={saveProfile} isLoading={busy === 'save-profile'}>
              保存
            </Button>
          </ModalFooter>
        </ModalContent>
      </Modal>
    </Box>
  );
}
