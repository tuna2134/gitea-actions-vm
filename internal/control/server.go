package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sort"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/controllerpb"
	"gitea-actions-vm/internal/imagefetch"
	"gitea-actions-vm/internal/pool"
	"gitea-actions-vm/internal/storage"
	"gitea-actions-vm/internal/vm"
)

// Server implements the controller gRPC service.  It is the only component
// that writes the bbolt database.
type Server struct {
	controllerpb.UnimplementedControllerServer
	manager *pool.Manager
	cfg     *config.Config
	logger  *slog.Logger
	version string
	started time.Time
}

// NewServer builds a controller gRPC server.
func NewServer(manager *pool.Manager, cfg *config.Config, version string, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{manager: manager, cfg: cfg, logger: logger, version: version, started: time.Now()}
}

// ListenAndServe starts the gRPC listener until ctx is canceled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	if s.cfg.GRPCAddr == "" {
		return errors.New("GAV_GRPC_ADDR is empty")
	}
	lis, err := net.Listen("tcp", s.cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("gRPC listen %s: %w", s.cfg.GRPCAddr, err)
	}
	opts := []grpc.ServerOption{}
	if s.cfg.GRPCToken != "" {
		opts = append(opts, grpc.UnaryInterceptor(s.authInterceptor()))
	}
	server := grpc.NewServer(opts...)
	controllerpb.RegisterControllerServer(server, s)
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(lis) }()
	s.logger.Info("controller gRPC listening", "addr", s.cfg.GRPCAddr, "auth", s.cfg.GRPCToken != "")
	select {
	case <-ctx.Done():
		server.GracefulStop()
		return nil
	case err := <-errCh:
		return err
	}
}

func (s *Server) authInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		values := md.Get("authorization")
		want := "Bearer " + s.cfg.GRPCToken
		if len(values) == 0 || values[0] != want {
			return nil, status.Error(codes.Unauthenticated, "invalid controller token")
		}
		return handler(ctx, req)
	}
}

func (s *Server) snapshot(ctx context.Context) (Snapshot, error) {
	cat := s.manager.Catalog().Snapshot()
	instances := s.manager.Instances()
	views := make([]Instance, 0, len(instances))
	for _, inst := range instances {
		views = append(views, s.instanceView(inst))
	}
	sort.Slice(views, func(i, j int) bool {
		if views[i].CreatedAt.Equal(views[j].CreatedAt) {
			return views[i].Name < views[j].Name
		}
		return views[i].CreatedAt.Before(views[j].CreatedAt)
	})
	queue := s.queue()
	gitea := s.giteaSettings()
	images := append([]catalog.Image{}, cat.Images...)
	profiles := append([]catalog.Profile{}, cat.Profiles...)
	poolSize := 0
	for _, profile := range profiles {
		poolSize += profile.PoolSize
	}
	labels := append([]string{}, s.cfg.RunnerLabels...)
	webhookConfigured := gitea.WebhookSecret != ""
	overview := Overview{
		Version:           s.version,
		UptimeSeconds:     int64(time.Since(s.started).Seconds()),
		PoolSize:          poolSize,
		Instances:         len(views),
		Queued:            len(queue),
		Queue:             queue,
		Mode:              cat.Mode,
		MaxVMs:            cat.MaxVMs,
		DHCP:              s.cfg.DHCP,
		WebhookConfigured: webhookConfigured,
		Images:            images,
		Profiles:          profiles,
		CatalogFile:       s.cfg.DBFile,
		Network: NetworkInfo{
			Mode:    map[bool]string{true: "bridge", false: "network"}[s.cfg.Bridge != ""],
			Bridge:  s.cfg.Bridge,
			Network: s.cfg.Network,
		},
		IP: IPInfo{
			CIDR:      s.cfg.IPCIDR,
			Range:     s.cfg.IPRange,
			Gateway:   s.cfg.IPGateway,
			DNS:       append([]string{}, s.cfg.DNS()...),
			MACPrefix: s.cfg.MACPrefix,
			Usable:    s.manager.UsableIPs(),
		},
		OS: OSInfo{
			ID:        s.cfg.OSID,
			Arch:      s.cfg.ArchForOSInfo(),
			BaseImage: s.cfg.BaseImage,
			MemoryMB:  s.cfg.MemoryMB,
			VCPUs:     s.cfg.VCPUs,
			DiskGB:    s.cfg.DiskGB,
		},
		Gitea: GiteaInfo{
			Configured:        gitea.URL != "" && gitea.RegistrationToken != "",
			URL:               gitea.URL,
			Labels:            labels,
			RunnerVersion:     s.cfg.RunnerVersion,
			Ephemeral:         s.cfg.RunnerEphemeral,
			Sudo:              s.cfg.RunnerSudo,
			JobScript:         s.cfg.JobEnabled(),
			WebhookConfigured: webhookConfigured,
			WebhookURL:        s.manager.WebhookURL(),
		},
		Storage: StorageInfo{Pool: s.cfg.StoragePool, Dir: s.cfg.StorageDir},
		Controller: ControllerInfo{
			ReconcileInterval: s.cfg.ReconcileInterval.String(),
			MaxLifetime:       s.cfg.MaxLifetime.String(),
			ShutdownGrace:     s.cfg.ShutdownGrace.String(),
		},
	}
	return Snapshot{
		Overview:  overview,
		Instances: views,
		Queue:     queue,
		Images:    images,
		Profiles:  profiles,
		Settings:  Settings{Mode: cat.Mode, MaxVMs: cat.MaxVMs},
		Gitea: GiteaSettings{
			URL:               gitea.URL,
			Configured:        gitea.URL != "" && gitea.RegistrationToken != "",
			WebhookConfigured: webhookConfigured,
			WebhookURL:        s.manager.WebhookURL(),
		},
	}, nil
}

func (s *Server) instanceView(inst pool.Instance) Instance {
	state := vm.StateUnknown
	if current, err := s.manager.InstanceState(inst.Name); err == nil {
		state = current
	} else if errors.Is(err, vm.ErrDomainNotFound) {
		state = vm.StateAbsent
	}
	age := int64(0)
	if !inst.CreatedAt.IsZero() {
		age = int64(time.Since(inst.CreatedAt).Seconds())
		if age < 0 {
			age = 0
		}
	}
	return Instance{
		Name: inst.Name, State: string(state), IP: inst.IP, MAC: inst.MAC,
		PrefixLen: inst.PrefixLen, Gateway: inst.Gateway, OSID: inst.OSID,
		JobID: inst.JobID, RunID: inst.RunID, Repo: inst.Repo,
		ImageID: inst.ImageID, Profile: inst.Profile, Bridge: inst.Bridge,
		Network: inst.Network, DHCP: inst.DHCP, Labels: append([]string{}, inst.Labels...),
		VCPUs: inst.VCPUs, MemoryMB: inst.MemoryMB, DiskGB: inst.DiskGB,
		StoragePool: inst.Pool, RootVolume: inst.RootVolume, SeedVolume: inst.SeedVolume,
		CreatedAt: inst.CreatedAt, AgeSeconds: age, Runner: inst.Runner,
	}
}

func (s *Server) queue() []QueueEntry {
	pending := s.manager.PendingJobs()
	out := make([]QueueEntry, 0, len(pending))
	now := time.Now()
	for index, job := range pending {
		waiting := int64(0)
		if !job.EnqueuedAt.IsZero() {
			waiting = int64(now.Sub(job.EnqueuedAt).Seconds())
			if waiting < 0 {
				waiting = 0
			}
		}
		out = append(out, QueueEntry{
			Position: index + 1, JobID: job.ID, RunID: job.RunID, Repo: job.Repo,
			Labels: append([]string{}, job.Labels...), WaitingSeconds: waiting,
		})
	}
	return out
}

func (s *Server) giteaSettings() catalog.Gitea { return s.manager.Gitea() }

func (s *Server) marshalSnapshot(ctx context.Context) (*controllerpb.Snapshot, error) {
	snap, err := s.snapshot(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &controllerpb.Snapshot{Json: data}, nil
}

func (s *Server) GetSnapshot(ctx context.Context, _ *controllerpb.Empty) (*controllerpb.Snapshot, error) {
	return s.marshalSnapshot(ctx)
}

func (s *Server) CreateInstance(ctx context.Context, req *controllerpb.CreateInstanceRequest) (*controllerpb.CreateInstanceResponse, error) {
	inst, err := s.manager.Create(ctx, req.Profile)
	if err != nil {
		return nil, controllerError(err)
	}
	snap, err := s.marshalSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	view, err := json.Marshal(s.instanceView(inst))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &controllerpb.CreateInstanceResponse{Snapshot: snap.Json, Instance: view}, nil
}

func (s *Server) DestroyInstance(ctx context.Context, req *controllerpb.NameRequest) (*controllerpb.Snapshot, error) {
	if err := s.manager.Destroy(ctx, req.Name); err != nil {
		return nil, controllerError(err)
	}
	return s.marshalSnapshot(ctx)
}

func (s *Server) Reconcile(ctx context.Context, _ *controllerpb.Empty) (*controllerpb.Snapshot, error) {
	if err := s.manager.Reconcile(ctx); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return s.marshalSnapshot(ctx)
}

func (s *Server) UpsertImage(ctx context.Context, req *controllerpb.JSONRequest) (*controllerpb.Snapshot, error) {
	var image catalog.Image
	if err := json.Unmarshal(req.Json, &image); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.prepareImage(ctx, &image); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.manager.Catalog().UpsertImage(image); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.triggerReconcile()
	return s.marshalSnapshot(ctx)
}

func (s *Server) prepareImage(ctx context.Context, image *catalog.Image) error {
	if image == nil {
		return errors.New("image is required")
	}
	existing, _ := s.manager.Catalog().Image(image.ID)
	needsDownload := image.Path == "" || !fileExists(image.Path)
	if existing.URL != "" && image.URL != "" && existing.URL != image.URL && existing.Path == image.Path {
		needsDownload = true
	}
	if image.URL != "" && needsDownload {
		downloadCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
		defer cancel()
		path, err := imagefetch.New(s.cfg.ImageCacheDir).Download(downloadCtx, image.URL)
		if err != nil {
			return err
		}
		image.Path = path
	}
	if image.Path == "" {
		return errors.New("path or url is required")
	}
	info, err := storage.InspectImage(image.Path)
	if err != nil {
		return err
	}
	if info.Format != "qcow2" {
		return fmt.Errorf("only qcow2 cloud images can be resized; %s is %s", image.Path, info.Format)
	}
	return nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func (s *Server) DeleteImage(ctx context.Context, req *controllerpb.NameRequest) (*controllerpb.Snapshot, error) {
	if err := s.manager.Catalog().DeleteImage(req.Name); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return s.marshalSnapshot(ctx)
}

func (s *Server) UpsertProfile(ctx context.Context, req *controllerpb.JSONRequest) (*controllerpb.Snapshot, error) {
	var profile catalog.Profile
	if err := json.Unmarshal(req.Json, &profile); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.manager.ValidateProfile(profile); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.manager.Catalog().UpsertProfile(profile); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.triggerReconcile()
	return s.marshalSnapshot(ctx)
}

func (s *Server) DeleteProfile(ctx context.Context, req *controllerpb.NameRequest) (*controllerpb.Snapshot, error) {
	if err := s.manager.Catalog().DeleteProfile(req.Name); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.triggerReconcile()
	return s.marshalSnapshot(ctx)
}

func (s *Server) UpdateSettings(ctx context.Context, req *controllerpb.JSONRequest) (*controllerpb.Snapshot, error) {
	var settings Settings
	if err := json.Unmarshal(req.Json, &settings); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.manager.Catalog().UpdateSettings(settings.Mode, settings.MaxVMs); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	s.triggerReconcile()
	return s.marshalSnapshot(ctx)
}

func (s *Server) UpdateGitea(ctx context.Context, req *controllerpb.JSONRequest) (*controllerpb.Snapshot, error) {
	var update GiteaUpdate
	if err := json.Unmarshal(req.Json, &update); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	gitea := s.manager.Gitea()
	if update.URL != nil {
		gitea.URL = *update.URL
	}
	if update.RegistrationToken != nil {
		gitea.RegistrationToken = *update.RegistrationToken
	}
	if update.WebhookSecret != nil {
		gitea.WebhookSecret = *update.WebhookSecret
	}
	if update.WebhookURL != nil {
		gitea.WebhookURL = *update.WebhookURL
	}
	if err := s.manager.Catalog().UpdateGitea(gitea); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return s.marshalSnapshot(ctx)
}

func (s *Server) ValidateProfile(ctx context.Context, req *controllerpb.JSONRequest) (*controllerpb.Empty, error) {
	var profile catalog.Profile
	if err := json.Unmarshal(req.Json, &profile); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.manager.ValidateProfile(profile); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &controllerpb.Empty{}, nil
}

func controllerError(err error) error {
	switch {
	case errors.Is(err, pool.ErrInstanceNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, pool.ErrMaxVMs), errors.Is(err, pool.ErrProfileCapacity):
		return status.Error(codes.ResourceExhausted, err.Error())
	case errors.Is(err, catalog.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, pool.ErrNoProfile):
		return status.Error(codes.InvalidArgument, err.Error())
	default:
		return status.Error(codes.Internal, err.Error())
	}
}

func (s *Server) triggerReconcile() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := s.manager.Reconcile(ctx); err != nil {
			s.logger.Error("reconcile after mutation failed", "error", err)
		}
	}()
}
