/** @type {import('next').NextConfig} */
const nextConfig = {
  // Static HTML export: the Go server serves ./out at /.
  output: 'export',
  trailingSlash: true,
  images: { unoptimized: true },
  eslint: { ignoreDuringBuilds: true },
};

export default nextConfig;
