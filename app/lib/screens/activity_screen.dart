import 'package:flutter/material.dart';
import 'package:intl/intl.dart';
import 'package:provider/provider.dart';
import '../models/device.dart';
import '../providers/home_provider.dart';
import '../theme/app_theme.dart';

class ActivityScreen extends StatefulWidget {
  const ActivityScreen({super.key});

  @override
  State<ActivityScreen> createState() => _ActivityScreenState();
}

class _ActivityScreenState extends State<ActivityScreen> {
  String _selectedCategory = 'All';
  String _viewMode = 'live'; // 'live' or 'archive'
  String? _selectedDate;
  bool _loadingArchive = false;

  Color _getCategoryColor(String cat) {
    switch (cat.toLowerCase()) {
      case 'security':
        return AppTheme.accentGreen;
      case 'ai':
      case 'assistant':
        return AppTheme.primary;
      case 'scene':
      case 'automation':
        return AppTheme.accentAmber;
      case 'hardware':
      default:
        return AppTheme.accentCyan;
    }
  }

  IconData _getCategoryIcon(String cat) {
    switch (cat.toLowerCase()) {
      case 'security':
        return Icons.shield_rounded;
      case 'ai':
      case 'assistant':
        return Icons.auto_awesome_rounded;
      case 'scene':
      case 'automation':
        return Icons.flash_on_rounded;
      case 'hardware':
      default:
        return Icons.memory_rounded;
    }
  }

  void _confirmClear(BuildContext context, HomeProvider provider) {
    showDialog(
      context: context,
      builder: (ctx) => AlertDialog(
        backgroundColor: AppTheme.card,
        shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
        title: const Text('Clear Activity Ledger?'),
        content: const Text(
          'This will purge all logged hardware events and audit records from the gateway.',
          style: TextStyle(fontSize: 13, color: AppTheme.textMuted),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx),
            child: const Text('Cancel', style: TextStyle(color: AppTheme.textMuted)),
          ),
          ElevatedButton(
            style: ElevatedButton.styleFrom(backgroundColor: Colors.redAccent),
            onPressed: () {
              provider.clearActivityLedger();
              Navigator.pop(ctx);
            },
            child: const Text('Clear All', style: TextStyle(color: Colors.white)),
          ),
        ],
      ),
    );
  }

  void _switchToArchive(HomeProvider provider) async {
    setState(() {
      _viewMode = 'archive';
      _loadingArchive = true;
    });
    await provider.loadStorageDates(type: 'activities');
    if (provider.storageDates.isNotEmpty) {
      _selectedDate ??= provider.storageDates.first;
      await provider.loadArchivedActivities(_selectedDate!);
    }
    if (mounted) setState(() => _loadingArchive = false);
  }

  void _triggerArchival(BuildContext context, HomeProvider provider) async {
    final success = await provider.archiveOldActivities(hours: 24);
    if (context.mounted) {
      ScaffoldMessenger.of(context).showSnackBar(
        SnackBar(
          content: Text(success ? 'Events older than 24h archived to RustFS.' : 'Archival complete or no eligible events.'),
          behavior: SnackBarBehavior.floating,
        ),
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final provider = context.watch<HomeProvider>();

    final List<ActivityItem> baseList = _viewMode == 'live' ? provider.activities : provider.archivedActivities;

    final filteredActivities = _selectedCategory == 'All'
        ? baseList
        : baseList.where((a) => a.category.toLowerCase() == _selectedCategory.toLowerCase()).toList();

    return Scaffold(
      appBar: AppBar(
        title: const Text('System Audit Ledger'),
        actions: [
          if (_viewMode == 'live') ...[
            IconButton(
              icon: const Icon(Icons.archive_outlined, size: 20, color: AppTheme.accentCyan),
              tooltip: 'Archive >24h to RustFS',
              onPressed: () => _triggerArchival(context, provider),
            ),
            IconButton(
              icon: const Icon(Icons.delete_outline_rounded, size: 20, color: AppTheme.textDim),
              tooltip: 'Clear Audit Logs',
              onPressed: () => _confirmClear(context, provider),
            ),
          ],
        ],
      ),
      body: Center(
        child: ConstrainedBox(
          constraints: const BoxConstraints(maxWidth: 1100),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              // Segmented Live vs RustFS Archive selector
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
                child: Row(
                  children: [
                    Expanded(
                      child: Container(
                        padding: const EdgeInsets.all(4),
                        decoration: BoxDecoration(
                          color: AppTheme.card,
                          borderRadius: BorderRadius.circular(12),
                          border: Border.all(color: AppTheme.cardBorder),
                        ),
                        child: Row(
                          children: [
                            Expanded(
                              child: GestureDetector(
                                onTap: () => setState(() => _viewMode = 'live'),
                                child: Container(
                                  padding: const EdgeInsets.symmetric(vertical: 8),
                                  decoration: BoxDecoration(
                                    color: _viewMode == 'live' ? AppTheme.primary : Colors.transparent,
                                    borderRadius: BorderRadius.circular(8),
                                  ),
                                  alignment: Alignment.center,
                                  child: Text(
                                    'Live Timeline',
                                    style: TextStyle(
                                      fontSize: 12,
                                      fontWeight: FontWeight.w700,
                                      color: _viewMode == 'live' ? Colors.white : AppTheme.textMuted,
                                    ),
                                  ),
                                ),
                              ),
                            ),
                            Expanded(
                              child: GestureDetector(
                                onTap: () => _switchToArchive(provider),
                                child: Container(
                                  padding: const EdgeInsets.symmetric(vertical: 8),
                                  decoration: BoxDecoration(
                                    color: _viewMode == 'archive' ? AppTheme.primary : Colors.transparent,
                                    borderRadius: BorderRadius.circular(8),
                                  ),
                                  alignment: Alignment.center,
                                  child: Text(
                                    'RustFS Archives (24h+)',
                                    style: TextStyle(
                                      fontSize: 12,
                                      fontWeight: FontWeight.w700,
                                      color: _viewMode == 'archive' ? Colors.white : AppTheme.textMuted,
                                    ),
                                  ),
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                  ],
                ),
              ),

              // If Archive mode, show Date Selector dropdown
              if (_viewMode == 'archive') ...[
                Padding(
                  padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
                  child: Row(
                    children: [
                      const Icon(Icons.calendar_today_rounded, size: 16, color: AppTheme.accentCyan),
                      const SizedBox(width: 8),
                      const Text(
                        'Archive Date:',
                        style: TextStyle(fontSize: 12, fontWeight: FontWeight.bold, color: AppTheme.textMain),
                      ),
                      const SizedBox(width: 12),
                      if (provider.storageDates.isEmpty)
                        const Text(
                          'No historical archives in RustFS',
                          style: TextStyle(fontSize: 12, color: AppTheme.textMuted),
                        )
                      else
                        DropdownButton<String>(
                          value: _selectedDate ?? (provider.storageDates.isNotEmpty ? provider.storageDates.first : null),
                          dropdownColor: AppTheme.card,
                          style: const TextStyle(fontSize: 12, color: AppTheme.textMain, fontWeight: FontWeight.w600),
                          underline: const SizedBox(),
                          items: provider.storageDates.map((d) {
                            return DropdownMenuItem(value: d, child: Text(d));
                          }).toList(),
                          onChanged: (newDate) async {
                            if (newDate != null) {
                              setState(() {
                                _selectedDate = newDate;
                                _loadingArchive = true;
                              });
                              await provider.loadArchivedActivities(newDate);
                              if (mounted) setState(() => _loadingArchive = false);
                            }
                          },
                        ),
                      const Spacer(),
                      IconButton(
                        icon: const Icon(Icons.refresh_rounded, size: 18, color: AppTheme.textDim),
                        tooltip: 'Refresh Archives',
                        onPressed: () => _switchToArchive(provider),
                      ),
                    ],
                  ),
                ),
              ],

              // Filter chips
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
                child: SingleChildScrollView(
                  scrollDirection: Axis.horizontal,
                  child: Row(
                    children: ['All', 'Hardware', 'Security', 'AI', 'Scene'].map((cat) {
                      final isSelected = _selectedCategory.toLowerCase() == cat.toLowerCase();
                      return Padding(
                        padding: const EdgeInsets.only(right: 6),
                        child: FilterChip(
                          selected: isSelected,
                          label: Text(cat),
                          labelStyle: TextStyle(
                            fontSize: 11,
                            fontWeight: isSelected ? FontWeight.w700 : FontWeight.w500,
                            color: isSelected ? Colors.white : AppTheme.textMuted,
                          ),
                          selectedColor: AppTheme.primary,
                          backgroundColor: AppTheme.card,
                          side: BorderSide(color: isSelected ? AppTheme.primary : AppTheme.cardBorder),
                          shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(16)),
                          onSelected: (_) => setState(() => _selectedCategory = cat),
                        ),
                      );
                    }).toList(),
                  ),
                ),
              ),

              // Total events counter
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
                child: Row(
                  mainAxisAlignment: MainAxisAlignment.spaceBetween,
                  children: [
                    Flexible(
                      child: Text(
                        '${filteredActivities.length} Events in ${_viewMode == 'live' ? "Live Ledger" : "RustFS Archive"}',
                        style: const TextStyle(fontSize: 12, fontWeight: FontWeight.w600, color: AppTheme.textMuted),
                        overflow: TextOverflow.ellipsis,
                      ),
                    ),
                    const SizedBox(width: 8),
                    Row(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        Icon(
                          _viewMode == 'live' ? Icons.lock_clock_rounded : Icons.cloud_done_rounded,
                          size: 12,
                          color: _viewMode == 'live' ? AppTheme.accentGreen : AppTheme.accentCyan,
                        ),
                        const SizedBox(width: 4),
                        Text(
                          _viewMode == 'live' ? 'Tamper-Evident Ledger' : 'RustFS Immutable Object',
                          style: TextStyle(
                            fontSize: 11,
                            fontWeight: FontWeight.w600,
                            color: _viewMode == 'live' ? AppTheme.accentGreen : AppTheme.accentCyan,
                          ),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
              const SizedBox(height: 6),

              // Ledger timeline list
              Expanded(
                child: _loadingArchive
                    ? const Center(child: CircularProgressIndicator(color: AppTheme.primary))
                    : filteredActivities.isEmpty
                        ? Center(
                            child: Column(
                              mainAxisAlignment: MainAxisAlignment.center,
                              children: [
                                const Icon(Icons.history_toggle_off_rounded, size: 48, color: AppTheme.textDim),
                                const SizedBox(height: 12),
                                Text(
                                  _viewMode == 'live' ? 'No audit activities recorded' : 'No archived activities found for date',
                                  style: const TextStyle(fontSize: 14, color: AppTheme.textMuted),
                                ),
                                Text(
                                  _selectedCategory == 'All'
                                      ? 'Gateway is idling with no state changes'
                                      : 'No events under $_selectedCategory category',
                                  style: const TextStyle(fontSize: 12, color: AppTheme.textDim),
                                ),
                              ],
                            ),
                          )
                        : ListView.separated(
                            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
                            itemCount: filteredActivities.length,
                            separatorBuilder: (context, index) => const SizedBox(height: 8),
                            itemBuilder: (context, index) {
                              final item = filteredActivities[index];
                              final catColor = _getCategoryColor(item.category);
                              final catIcon = _getCategoryIcon(item.category);

                              return Container(
                                padding: const EdgeInsets.all(12),
                                decoration: BoxDecoration(
                                  color: AppTheme.card,
                                  borderRadius: BorderRadius.circular(14),
                                  border: Border.all(color: AppTheme.cardBorder),
                                ),
                                child: Row(
                                  crossAxisAlignment: CrossAxisAlignment.start,
                                  children: [
                                    Container(
                                      padding: const EdgeInsets.all(8),
                                      decoration: BoxDecoration(
                                        color: catColor.withValues(alpha: 0.12),
                                        borderRadius: BorderRadius.circular(10),
                                        border: Border.all(color: catColor.withValues(alpha: 0.3)),
                                      ),
                                      child: Icon(catIcon, size: 16, color: catColor),
                                    ),
                                    const SizedBox(width: 12),
                                    Expanded(
                                      child: Column(
                                        crossAxisAlignment: CrossAxisAlignment.start,
                                        children: [
                                          Text(
                                            item.message,
                                            style: const TextStyle(
                                              fontSize: 13,
                                              fontWeight: FontWeight.w600,
                                              color: AppTheme.textMain,
                                            ),
                                          ),
                                          const SizedBox(height: 4),
                                          Row(
                                            children: [
                                              Container(
                                                padding: const EdgeInsets.symmetric(horizontal: 5, vertical: 1.5),
                                                decoration: BoxDecoration(
                                                  color: AppTheme.surface,
                                                  borderRadius: BorderRadius.circular(4),
                                                ),
                                                child: Text(
                                                  item.source.toUpperCase(),
                                                  style: const TextStyle(
                                                    fontSize: 9,
                                                    fontWeight: FontWeight.w700,
                                                    letterSpacing: 0.5,
                                                    color: AppTheme.textDim,
                                                    fontFamily: 'monospace',
                                                  ),
                                                ),
                                              ),
                                              const SizedBox(width: 8),
                                              Text(
                                                DateFormat('MMM dd, HH:mm:ss').format(item.timestamp),
                                                style: const TextStyle(
                                                  fontSize: 11,
                                                  color: AppTheme.textMuted,
                                                ),
                                              ),
                                            ],
                                          ),
                                        ],
                                      ),
                                    ),
                                  ],
                                ),
                              );
                            },
                          ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
