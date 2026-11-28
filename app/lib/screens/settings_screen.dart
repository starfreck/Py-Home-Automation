import 'package:flutter/material.dart';
import 'package:provider/provider.dart';
import '../providers/home_provider.dart';
import '../theme/app_theme.dart';

class SettingsScreen extends StatefulWidget {
  const SettingsScreen({super.key});

  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  late TextEditingController _urlController;
  bool _isTesting = false;
  String? _testResult;
  String _selectedVoice = 'af_heart';
  late TextEditingController _ttsEndpointController;
  bool _isSavingVoice = false;

  final List<Map<String, String>> _kokoroVoices = const [
    {'id': 'af_heart', 'name': 'Heart (af_heart) - Flagship Natural', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_bella', 'name': 'Bella (af_bella) - Warm & Conversational', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_nicole', 'name': 'Nicole (af_nicole) - Crisp & Clear', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_aoede', 'name': 'Aoede (af_aoede) - Melodic & Soft', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_kore', 'name': 'Kore (af_kore) - Direct & Focused', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_nova', 'name': 'Nova (af_nova) - Energetic & Bright', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_sky', 'name': 'Sky (af_sky) - Airy & Gentle', 'gender': 'Female', 'accent': 'US'},
    {'id': 'af_alloy', 'name': 'Alloy (af_alloy) - Modern Assistant', 'gender': 'Female', 'accent': 'US'},
    {'id': 'am_adam', 'name': 'Adam (am_adam) - Deep & Authoritative', 'gender': 'Male', 'accent': 'US'},
    {'id': 'am_echo', 'name': 'Echo (am_echo) - Natural & Clear', 'gender': 'Male', 'accent': 'US'},
    {'id': 'am_eric', 'name': 'Eric (am_eric) - Friendly & Casual', 'gender': 'Male', 'accent': 'US'},
    {'id': 'am_michael', 'name': 'Michael (am_michael) - Warm Broadcast', 'gender': 'Male', 'accent': 'US'},
    {'id': 'am_onyx', 'name': 'Onyx (am_onyx) - Deep Baritone', 'gender': 'Male', 'accent': 'US'},
    {'id': 'bf_alice', 'name': 'Alice (bf_alice) - Refined British RP', 'gender': 'Female', 'accent': 'UK'},
    {'id': 'bf_emma', 'name': 'Emma (bf_emma) - Polite & Warm', 'gender': 'Female', 'accent': 'UK'},
    {'id': 'bm_george', 'name': 'George (bm_george) - Classic British', 'gender': 'Male', 'accent': 'UK'},
    {'id': 'bm_fable', 'name': 'Fable (bm_fable) - Narrative & Rich', 'gender': 'Male', 'accent': 'UK'},
  ];

  @override
  void initState() {
    super.initState();
    final provider = context.read<HomeProvider>();
    _urlController = TextEditingController(text: provider.baseUrl);
    _ttsEndpointController = TextEditingController(text: 'http://localhost:8880/v1/audio/speech');
    _loadVoiceSettings(provider);
  }

  void _loadVoiceSettings(HomeProvider provider) async {
    final s = await provider.gateway.fetchSettings();
    if (s != null && mounted) {
      setState(() {
        if (s['tts_voice'] is String && (s['tts_voice'] as String).isNotEmpty) {
          _selectedVoice = s['tts_voice'];
        }
        if (s['tts_endpoint'] is String && (s['tts_endpoint'] as String).isNotEmpty) {
          _ttsEndpointController.text = s['tts_endpoint'];
        }
      });
    }
  }

  void _saveVoiceSettings(HomeProvider provider) async {
    setState(() => _isSavingVoice = true);
    final ok = await provider.gateway.updateSettings({
      'tts_provider': 'kokoro',
      'tts_voice': _selectedVoice,
      'tts_endpoint': _ttsEndpointController.text.trim(),
    });
    if (mounted) {
      setState(() => _isSavingVoice = false);
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(ok ? 'Kokoro-82M voice saved: $_selectedVoice' : 'Failed to save voice settings'),
          backgroundColor: ok ? AppTheme.accentGreen : Colors.redAccent,
        ),
      );
    }
  }

  @override
  void dispose() {
    _urlController.dispose();
    _ttsEndpointController.dispose();
    super.dispose();
  }

  void _testConnection(HomeProvider provider) async {
    setState(() {
      _isTesting = true;
      _testResult = null;
    });

    final target = _urlController.text.trim();
    provider.updateGatewayUrl(target);
    await provider.pingStatus();

    setState(() {
      _isTesting = false;
      if (provider.isConnected) {
        _testResult = 'Connected to ${provider.status?.gateway ?? "OmniHome Hub"} (${provider.latencyMs}ms latency)';
      } else {
        _testResult = 'Connection failed to $target. Verify host and port.';
      }
    });
  }

  String _formatUptime(int seconds) {
    if (seconds <= 0) return '0m';
    final d = seconds ~/ 86400;
    final h = (seconds % 86400) ~/ 3600;
    final m = (seconds % 3600) ~/ 60;
    if (d > 0) return '${d}d ${h}h ${m}m';
    if (h > 0) return '${h}h ${m}m';
    return '${m}m ${seconds % 60}s';
  }

  Widget _buildAccountCard(HomeProvider provider) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.card,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: AppTheme.cardBorder),
      ),
      child: Row(
        children: [
          CircleAvatar(
            radius: 22,
            backgroundColor: AppTheme.accentCyan.withValues(alpha: 0.2),
            child: Text(
              (provider.currentUser?.name.isNotEmpty == true)
                  ? provider.currentUser!.name.substring(0, 1).toUpperCase()
                  : 'U',
              style: const TextStyle(fontWeight: FontWeight.bold, color: AppTheme.accentCyan),
            ),
          ),
          const SizedBox(width: 14),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  provider.currentUser?.name ?? 'Authenticated Tenant',
                  style: const TextStyle(fontSize: 15, fontWeight: FontWeight.bold, color: AppTheme.textMain),
                ),
                const SizedBox(height: 2),
                Text(
                  provider.currentUser?.email ?? 'tenant@omnihome.cloud',
                  style: const TextStyle(fontSize: 12, color: AppTheme.textMuted),
                ),
              ],
            ),
          ),
          IconButton(
            onPressed: () => provider.logout(),
            icon: const Icon(Icons.logout_rounded, color: Colors.redAccent, size: 20),
            tooltip: 'Sign Out',
          ),
        ],
      ),
    );
  }

  Widget _buildGatewayCard(HomeProvider provider) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.card,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: AppTheme.cardBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Row(
            children: [
              Icon(Icons.router_rounded, size: 20, color: AppTheme.primary),
              SizedBox(width: 8),
              Expanded(
                child: Text(
                  'Gateway Server Endpoint',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700, color: AppTheme.textMain),
                ),
              ),
            ],
          ),
          const SizedBox(height: 6),
          const Text(
            'Specify the IP address or hostname of your Go/Raspberry Pi hub.',
            style: TextStyle(fontSize: 12, color: AppTheme.textMuted),
          ),
          const SizedBox(height: 14),
          TextField(
            controller: _urlController,
            style: const TextStyle(fontSize: 13, color: AppTheme.textMain),
            decoration: InputDecoration(
              labelText: 'Gateway Base URL',
              hintText: 'http://localhost:8080 or http://192.168.1.100:8080',
              prefixIcon: const Icon(Icons.link_rounded, size: 18, color: AppTheme.textDim),
              filled: true,
              fillColor: AppTheme.surface,
              border: OutlineInputBorder(borderRadius: BorderRadius.circular(12)),
            ),
          ),
          const SizedBox(height: 12),
          SizedBox(
            width: double.infinity,
            child: ElevatedButton.icon(
              style: ElevatedButton.styleFrom(
                backgroundColor: AppTheme.primary,
                shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(12)),
                padding: const EdgeInsets.symmetric(vertical: 12),
              ),
              onPressed: _isTesting ? null : () => _testConnection(provider),
              icon: _isTesting
                  ? const SizedBox(
                      width: 14,
                      height: 14,
                      child: CircularProgressIndicator(strokeWidth: 2, color: Colors.white),
                    )
                  : const Icon(Icons.network_check_rounded, size: 18, color: Colors.white),
              label: Text(
                _isTesting ? 'Pinging Gateway...' : 'Apply & Test Connection',
                style: const TextStyle(fontWeight: FontWeight.w700, color: Colors.white),
              ),
            ),
          ),
          if (_testResult != null) ...[
            const SizedBox(height: 10),
            Container(
              padding: const EdgeInsets.all(10),
              decoration: BoxDecoration(
                color: provider.isConnected
                    ? AppTheme.accentGreen.withValues(alpha: 0.12)
                    : Colors.redAccent.withValues(alpha: 0.12),
                borderRadius: BorderRadius.circular(10),
                border: Border.all(
                  color: provider.isConnected
                      ? AppTheme.accentGreen.withValues(alpha: 0.3)
                      : Colors.redAccent.withValues(alpha: 0.3),
                ),
              ),
              child: Row(
                children: [
                  Icon(
                    provider.isConnected ? Icons.check_circle_rounded : Icons.error_rounded,
                    size: 16,
                    color: provider.isConnected ? AppTheme.accentGreen : Colors.redAccent,
                  ),
                  const SizedBox(width: 8),
                  Expanded(
                    child: Text(
                      _testResult!,
                      style: TextStyle(
                        fontSize: 11,
                        fontWeight: FontWeight.w600,
                        color: provider.isConnected ? AppTheme.accentGreen : Colors.redAccent,
                      ),
                    ),
                  ),
                ],
              ),
            ),
          ],
        ],
      ),
    );
  }

  Widget _buildKokoroVoiceCard(HomeProvider provider) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.card,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: AppTheme.cardBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Row(
            children: [
              Icon(Icons.record_voice_over_rounded, size: 20, color: AppTheme.accentAmber),
              SizedBox(width: 8),
              Expanded(
                child: Text(
                  'Kokoro-82M Voice Synthesis',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700, color: AppTheme.textMain),
                ),
              ),
            ],
          ),
          const SizedBox(height: 6),
          const Text(
            'Configure your preferred Kokoro-82M neural TTS voice and server endpoint.',
            style: TextStyle(fontSize: 12, color: AppTheme.textMuted),
          ),
          const SizedBox(height: 14),
          DropdownButtonFormField<String>(
            value: _kokoroVoices.any((v) => v['id'] == _selectedVoice) ? _selectedVoice : 'af_heart',
            decoration: InputDecoration(
              labelText: 'Kokoro Voice Profile',
              filled: true,
              fillColor: AppTheme.surface,
              prefixIcon: const Icon(Icons.mic_rounded, size: 18, color: AppTheme.textDim),
              border: OutlineInputBorder(borderRadius: BorderRadius.circular(12)),
            ),
            dropdownColor: AppTheme.card,
            items: _kokoroVoices.map((v) {
              return DropdownMenuItem<String>(
                value: v['id'],
                child: Text(
                  v['name']!,
                  style: const TextStyle(fontSize: 12, color: AppTheme.textMain),
                  overflow: TextOverflow.ellipsis,
                ),
              );
            }).toList(),
            onChanged: (val) {
              if (val != null) setState(() => _selectedVoice = val);
            },
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _ttsEndpointController,
            style: const TextStyle(fontSize: 13, color: AppTheme.textMain),
            decoration: InputDecoration(
              labelText: 'Kokoro TTS Endpoint',
              hintText: 'http://localhost:8880/v1/audio/speech',
              prefixIcon: const Icon(Icons.dns_rounded, size: 18, color: AppTheme.textDim),
              filled: true,
              fillColor: AppTheme.surface,
              border: OutlineInputBorder(borderRadius: BorderRadius.circular(12)),
            ),
          ),
          const SizedBox(height: 12),
          SizedBox(
            width: double.infinity,
            child: ElevatedButton.icon(
              style: ElevatedButton.styleFrom(
                backgroundColor: AppTheme.accentAmber,
                shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(12)),
                padding: const EdgeInsets.symmetric(vertical: 12),
              ),
              onPressed: _isSavingVoice ? null : () => _saveVoiceSettings(provider),
              icon: _isSavingVoice
                  ? const SizedBox(width: 14, height: 14, child: CircularProgressIndicator(strokeWidth: 2, color: Colors.black))
                  : const Icon(Icons.check_rounded, size: 18, color: Colors.black),
              label: Text(
                _isSavingVoice ? 'Saving Voice...' : 'Save Voice Profile',
                style: const TextStyle(fontWeight: FontWeight.w700, color: Colors.black),
              ),
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildTelemetryCard(HomeProvider provider, dynamic status) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.card,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: AppTheme.cardBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Row(
            children: [
              Icon(Icons.developer_board_rounded, size: 20, color: AppTheme.accentCyan),
              SizedBox(width: 8),
              Expanded(
                child: Text(
                  'Hub Hardware & Specs',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700, color: AppTheme.textMain),
                ),
              ),
            ],
          ),
          const SizedBox(height: 14),
          _buildSpecRow('Gateway Daemon', status?.gateway ?? 'OmniHome Main Hub'),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow('Firmware Version', status?.version ?? '2.4.0 (Synapse Engine)'),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow('System Uptime', _formatUptime(status?.uptimeSeconds ?? 1420)),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow(
            'Edge Reverse Tunnel',
            provider.isEdgeOnline ? '🟢 Connected (Raspberry Pi Online)' : '🔴 Offline (Run omnihome-edge start)',
          ),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow('CPU Temp', '${provider.telemetry.cpuTemp.toStringAsFixed(1)} °C'),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow('CPU Load', '${provider.telemetry.cpuUsage.toStringAsFixed(1)}%'),
          const Divider(color: AppTheme.cardBorder, height: 16),
          _buildSpecRow('RAM Usage', '${provider.telemetry.memoryUsage.toStringAsFixed(1)}%'),
        ],
      ),
    );
  }

  Widget _buildTopologyCard() {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: AppTheme.card,
        borderRadius: BorderRadius.circular(18),
        border: Border.all(color: AppTheme.cardBorder),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Row(
            children: [
              Icon(Icons.hub_rounded, size: 20, color: AppTheme.accentAmber),
              SizedBox(width: 8),
              Expanded(
                child: Text(
                  'Deployment Topology',
                  style: TextStyle(fontSize: 15, fontWeight: FontWeight.w700, color: AppTheme.textMain),
                ),
              ),
            ],
          ),
          const SizedBox(height: 10),
          const Text(
            'OmniHome runs fully offline-first with zero cloud dependencies required for local control, paired with Gemma 4 local AI inference.',
            style: TextStyle(fontSize: 12, color: AppTheme.textMuted, height: 1.4),
          ),
          const SizedBox(height: 14),
          Container(
            padding: const EdgeInsets.all(12),
            decoration: BoxDecoration(
              color: AppTheme.surface,
              borderRadius: BorderRadius.circular(12),
            ),
            child: const Row(
              mainAxisAlignment: MainAxisAlignment.spaceBetween,
              children: [
                Flexible(
                  child: Text(
                    'Edge Hardware Daemon',
                    style: TextStyle(fontSize: 12, fontWeight: FontWeight.w600),
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                SizedBox(width: 8),
                Text(
                  'edge/daemon.py',
                  style: TextStyle(fontSize: 11, fontFamily: 'monospace', color: AppTheme.accentCyan),
                ),
              ],
            ),
          ),
          const SizedBox(height: 8),
          Container(
            padding: const EdgeInsets.all(12),
            decoration: BoxDecoration(
              color: AppTheme.surface,
              borderRadius: BorderRadius.circular(12),
            ),
            child: const Row(
              mainAxisAlignment: MainAxisAlignment.spaceBetween,
              children: [
                Flexible(
                  child: Text(
                    'Core Gateway Engine',
                    style: TextStyle(fontSize: 12, fontWeight: FontWeight.w600),
                    overflow: TextOverflow.ellipsis,
                  ),
                ),
                SizedBox(width: 8),
                Text(
                  'Go 1.22+ Native',
                  style: TextStyle(fontSize: 11, fontFamily: 'monospace', color: AppTheme.accentGreen),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildAboutFooter() {
    return const Center(
      child: Column(
        children: [
          Text(
            'OmniHome Suite v2.4.0',
            style: TextStyle(fontSize: 12, fontWeight: FontWeight.w600, color: AppTheme.textMuted),
          ),
          SizedBox(height: 4),
          Text(
            'Multi-Platform Flutter Client • Cross-Platform Engine',
            style: TextStyle(fontSize: 11, color: AppTheme.textDim),
          ),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final provider = context.watch<HomeProvider>();
    final status = provider.status;

    return Scaffold(
      appBar: AppBar(
        title: const Text('Gateway & Settings'),
      ),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 1200),
          child: LayoutBuilder(
            builder: (context, constraints) {
              final isDesktop = constraints.maxWidth >= 900;
              if (isDesktop) {
                return SingleChildScrollView(
                  padding: const EdgeInsets.all(20),
                  child: Column(
                    children: [
                      Row(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          // Left Column
                          Expanded(
                            flex: 1,
                            child: Column(
                              children: [
                                _buildAccountCard(provider),
                                const SizedBox(height: 16),
                                _buildGatewayCard(provider),
                                const SizedBox(height: 16),
                                _buildKokoroVoiceCard(provider),
                              ],
                            ),
                          ),
                          const SizedBox(width: 20),
                          // Right Column
                          Expanded(
                            flex: 1,
                            child: Column(
                              children: [
                                _buildTelemetryCard(provider, status),
                                const SizedBox(height: 16),
                                _buildTopologyCard(),
                              ],
                            ),
                          ),
                        ],
                      ),
                      const SizedBox(height: 24),
                      _buildAboutFooter(),
                    ],
                  ),
                );
              } else {
                return SingleChildScrollView(
                  padding: const EdgeInsets.all(16),
                  child: Column(
                    children: [
                      _buildAccountCard(provider),
                      const SizedBox(height: 16),
                      _buildGatewayCard(provider),
                      const SizedBox(height: 16),
                      _buildKokoroVoiceCard(provider),
                      const SizedBox(height: 16),
                      _buildTelemetryCard(provider, status),
                      const SizedBox(height: 16),
                      _buildTopologyCard(),
                      const SizedBox(height: 24),
                      _buildAboutFooter(),
                    ],
                  ),
                );
              }
            },
          ),
        ),
      ),
    );
  }

  Widget _buildSpecRow(String label, String value) {
    return Row(
      mainAxisAlignment: MainAxisAlignment.spaceBetween,
      children: [
        Text(
          label,
          style: const TextStyle(fontSize: 12, color: AppTheme.textMuted),
        ),
        const SizedBox(width: 8),
        Flexible(
          child: Text(
            value,
            style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w700, color: AppTheme.textMain),
            overflow: TextOverflow.ellipsis,
            textAlign: TextAlign.end,
          ),
        ),
      ],
    );
  }
}
