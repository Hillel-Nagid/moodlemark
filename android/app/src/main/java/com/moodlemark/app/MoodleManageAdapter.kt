package com.moodlemark.app

import android.content.res.ColorStateList
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import androidx.core.content.ContextCompat
import androidx.recyclerview.widget.RecyclerView
import com.moodlemark.app.databinding.ItemMoodleManageBinding

class MoodleManageAdapter(
    private val onSelect: (MoodleConnection) -> Unit,
    private val onBrowserSignIn: (MoodleConnection) -> Unit,
    private val onEdit: (MoodleConnection) -> Unit,
    private val onClearSession: (MoodleConnection) -> Unit,
    private val onRemove: (MoodleConnection) -> Unit,
) : RecyclerView.Adapter<MoodleManageAdapter.Holder>() {

    private var items: List<MoodleConnection> = emptyList()
    private var activeId: Long = -1L

    fun submit(moodles: List<MoodleConnection>, selectedId: Long) {
        items = moodles
        activeId = selectedId
        notifyDataSetChanged()
    }

    override fun onCreateViewHolder(parent: ViewGroup, viewType: Int): Holder {
        val binding = ItemMoodleManageBinding.inflate(LayoutInflater.from(parent.context), parent, false)
        return Holder(binding)
    }

    override fun onBindViewHolder(holder: Holder, position: Int) {
        holder.bind(items[position], activeId)
    }

    override fun getItemCount(): Int = items.size

    inner class Holder(private val binding: ItemMoodleManageBinding) : RecyclerView.ViewHolder(binding.root) {
        fun bind(item: MoodleConnection, selectedId: Long) {
            val ctx = binding.root.context
            val isActive = item.id == selectedId

            binding.moodleItemName.text = item.displayName
            val host = MoodleConnection.hostOf(item.url)
            binding.moodleItemSubtitle.text = when {
                item.moodleEmail.isNotBlank() -> listOf(item.moodleEmail, host)
                    .filter { it.isNotBlank() }
                    .joinToString(" · ")
                item.isBrowserAuth && host.isNotBlank() -> ctx.getString(R.string.browser_auth_subtitle, host)
                else -> host.ifBlank { item.url }
            }

            binding.moodleItemActiveBadge.visibility = if (isActive) View.VISIBLE else View.GONE
            binding.moodleItemCard.strokeColor = ContextCompat.getColor(
                ctx,
                if (isActive) R.color.brand_primary else R.color.border_hairline,
            )

            val (statusLabel, fgRes, bgRes) = when {
                item.isReady -> {
                    val ago = TimeFormat.formatRelative(item.warmedAt)
                    val label = if (ago.isNotBlank()) ctx.getString(R.string.status_ready_ago, ago)
                    else ctx.getString(R.string.status_ready)
                    Triple(label, R.color.status_ok_fg, R.color.status_ok_bg)
                }
                item.hasError -> Triple(
                    ctx.getString(R.string.status_needs_attention),
                    R.color.status_warn_fg,
                    R.color.status_warn_bg,
                )
                item.sessionState == "stale" -> Triple(
                    ctx.getString(R.string.status_stale),
                    R.color.status_warn_fg,
                    R.color.status_warn_bg,
                )
                else -> Triple(
                    ctx.getString(R.string.status_none),
                    R.color.status_neutral_fg,
                    R.color.status_neutral_bg,
                )
            }
            binding.moodleItemStatusText.text = statusLabel
            binding.moodleItemStatusText.setTextColor(ContextCompat.getColor(ctx, fgRes))
            binding.moodleItemStatusPill.backgroundTintList =
                ColorStateList.valueOf(ContextCompat.getColor(ctx, bgRes))
            binding.moodleItemStatusDot.backgroundTintList =
                ColorStateList.valueOf(ContextCompat.getColor(ctx, fgRes))

            binding.moodleItemSignInBtn.visibility =
                if (item.isBrowserAuth || item.needsBrowserSignIn) View.VISIBLE else View.GONE
            binding.moodleItemClearSessionBtn.visibility =
                if (item.isReady || item.hasSavedSession) View.VISIBLE else View.GONE

            binding.moodleItemCard.setOnClickListener { onSelect(item) }
            binding.moodleItemSignInBtn.setOnClickListener { onBrowserSignIn(item) }
            binding.moodleItemEditBtn.setOnClickListener { onEdit(item) }
            binding.moodleItemClearSessionBtn.setOnClickListener { onClearSession(item) }
            binding.moodleItemRemoveBtn.setOnClickListener { onRemove(item) }
        }
    }
}
