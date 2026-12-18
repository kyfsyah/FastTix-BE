package routes

import (
	"time"

	"fasttix-backend/controllers"
	"fasttix-backend/middleware"
	"fasttix-backend/models"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
)

func newAuthRateLimiter(max int, expiration time.Duration) fiber.Handler {
	return limiter.New(limiter.Config{
		Max:        max,
		Expiration: expiration,
		KeyGenerator: func(c *fiber.Ctx) string {
			return c.IP()
		},
		LimitReached: func(c *fiber.Ctx) error {
			return c.Status(fiber.StatusTooManyRequests).JSON(models.ErrorResponse{
				Message: "Terlalu banyak permintaan. Silakan coba lagi nanti.",
			})
		},
	})
}

func SetupRoutes(app *fiber.App) {
	api := app.Group("/api")

	registerLimiter := newAuthRateLimiter(5, time.Minute)
	loginLimiter := newAuthRateLimiter(5, time.Minute)
	refreshLimiter := newAuthRateLimiter(10, time.Minute)
	logoutLimiter := newAuthRateLimiter(10, time.Minute)
	forgotPasswordLimiter := newAuthRateLimiter(5, time.Minute)
	resetPasswordLimiter := newAuthRateLimiter(10, time.Minute)
	changePasswordLimiter := newAuthRateLimiter(10, time.Minute)

	// Auth routes
	api.Post("/register", registerLimiter, controllers.Register)
	api.Post("/login", loginLimiter, controllers.Login)
	api.Post("/refresh", refreshLimiter, controllers.RefreshToken)
	api.Post("/logout", logoutLimiter, controllers.Logout)
	api.Get("/profile", middleware.Protected, controllers.Profile)
	api.Put("/profile", middleware.Protected, controllers.UpdateProfile)
	api.Patch("/profile", middleware.Protected, controllers.UpdateProfile)
	api.Post("/profile/avatar", middleware.Protected, controllers.UploadMyAvatar)
	api.Put("/profile/avatar", middleware.Protected, controllers.UploadMyAvatar)
	api.Delete("/profile/avatar", middleware.Protected, controllers.DeleteMyAvatar)
	api.Post("/change-password", middleware.Protected, changePasswordLimiter, controllers.ChangePassword)
	api.Post("/forgot-password", forgotPasswordLimiter, controllers.ForgotPassword)
	api.Post("/reset-password", resetPasswordLimiter, controllers.ResetPassword)

	// Singer routes
	api.Get("/singers", controllers.GetSingers)
	api.Get("/singers/:id", controllers.GetSingerByID)
	api.Post("/singers", middleware.Protected, middleware.AdminOnly, controllers.CreateSinger)
	api.Put("/singers/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateSinger)
	api.Delete("/singers/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteSinger)

	// Band routes
	api.Get("/bands", controllers.GetBands)
	api.Get("/bands/:id", controllers.GetBandByID)
	api.Post("/bands", middleware.Protected, middleware.AdminOnly, controllers.CreateBand)
	api.Put("/bands/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateBand)
	api.Delete("/bands/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteBand)

	// Event routes
	api.Get("/events", controllers.GetEvents)
	api.Get("/events/:id", controllers.GetEventByID)
	api.Get("/organizer/events", middleware.Protected, middleware.AdminOrOrganizer, controllers.GetOrganizerEvents)
	api.Post("/events", middleware.Protected, middleware.AdminOrOrganizer, controllers.CreateEvent)
	api.Put("/events/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.UpdateEvent)
	api.Post("/events/:id/cancel", middleware.Protected, middleware.AdminOrOrganizer, controllers.CancelEventAndRefund)
	api.Get("/events/:id/refunds", middleware.Protected, middleware.AdminOrOrganizer, controllers.GetEventRefunds)
	api.Delete("/events/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.DeleteEvent)

	// Refund routes (Protected + AdminOrOrganizer)
	api.Post("/refunds/:id/process", middleware.Protected, middleware.AdminOrOrganizer, controllers.ProcessRefund)

	// Event Category routes
	api.Get("/event-categories", controllers.GetAllEventCategories)
	api.Get("/event-categories/:id", controllers.GetEventCategoryByID)
	api.Post("/event-categories", middleware.Protected, middleware.AdminOnly, controllers.CreateEventCategory)
	api.Put("/event-categories/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateEventCategory)
	api.Delete("/event-categories/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteEventCategory)

	// Ticket Category routes
	api.Get("/ticket-categories", controllers.GetAllTicketCategories)
	api.Get("/ticket-categories/:id", controllers.GetTicketCategoryByID)
	api.Post("/ticket-categories", middleware.Protected, middleware.AdminOnly, controllers.CreateTicketCategory)
	api.Put("/ticket-categories/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateTicketCategory)
	api.Patch("/ticket-categories/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateTicketCategory)
	api.Delete("/ticket-categories/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteTicketCategory)

	// Event Ticket routes
	api.Get("/events/:eventId/tickets", controllers.GetEventTickets)
	api.Get("/event-tickets/:id", controllers.GetEventTicketByID)
	api.Post("/events/:eventId/tickets", middleware.Protected, middleware.AdminOrOrganizer, controllers.CreateEventTicket)
	api.Put("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.UpdateEventTicket)
	api.Patch("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.UpdateEventTicket)
	api.Delete("/event-tickets/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.DeleteEventTicket)

	// Venue routes
	api.Get("/venues", controllers.GetVenues)
	api.Get("/venues/:id", controllers.GetVenueByID)
	api.Post("/venues", middleware.Protected, middleware.AdminOnly, controllers.CreateVenue)
	api.Put("/venues/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateVenue)
	api.Patch("/venues/:id", middleware.Protected, middleware.AdminOnly, controllers.PatchVenue)
	api.Delete("/venues/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteVenue)
	api.Post("/venues/:id/layout", middleware.Protected, middleware.AdminOnly, controllers.UploadVenueLayout)
	api.Put("/venues/:id/layout", middleware.Protected, middleware.AdminOnly, controllers.UploadVenueLayout)
	api.Delete("/venues/:id/layout", middleware.Protected, middleware.AdminOnly, controllers.DeleteVenueLayout)

	// Venue Area routes
	api.Get("/venues/:venueId/areas", controllers.GetVenueAreas)
	api.Get("/venue-areas/:id", controllers.GetVenueAreaByID)
	api.Post("/venues/:venueId/areas", middleware.Protected, middleware.AdminOnly, controllers.CreateVenueArea)
	api.Put("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateVenueArea)
	api.Patch("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, controllers.PatchVenueArea)
	api.Delete("/venue-areas/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteVenueArea)

	// Venue Seat routes
	api.Get("/venue-areas/:areaId/seats", controllers.GetVenueSeats)
	api.Get("/venue-seats/:id", controllers.GetVenueSeatByID)
	api.Post("/venue-areas/:areaId/seats", middleware.Protected, middleware.AdminOnly, controllers.CreateVenueSeat)
	api.Post("/venue-areas/:areaId/seats/bulk", middleware.Protected, middleware.AdminOnly, controllers.BulkCreateVenueSeats)
	api.Put("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateVenueSeat)
	api.Patch("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, controllers.PatchVenueSeat)
	api.Delete("/venue-seats/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteVenueSeat)

	// User & Role Management routes (Admin / Superadmin)
	api.Get("/roles", middleware.Protected, middleware.AdminOnly, controllers.GetAllRoles)
	api.Get("/users", middleware.Protected, middleware.AdminOnly, controllers.GetAllUsers)
	api.Get("/users/:id", middleware.Protected, middleware.AdminOnly, controllers.GetUserByID)
	api.Post("/users", middleware.Protected, middleware.AdminOnly, controllers.CreateUser)
	api.Put("/users/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateUser)
	api.Patch("/users/:id", middleware.Protected, middleware.AdminOnly, controllers.UpdateUser)
	api.Delete("/users/:id", middleware.Protected, middleware.AdminOnly, controllers.DeleteUser)

	// Organizer Registration Invitation routes (Admin / Superadmin)
	api.Get("/organizer-registration-invitations/validate", controllers.ValidateOrganizerRegistrationInvitation)
	api.Post("/organizer-registration-invitations/accept", controllers.AcceptOrganizerRegistrationInvitation)
	api.Post("/organizer-registration-invitations", middleware.Protected, middleware.AdminOnly, controllers.CreateOrganizerRegistrationInvitation)

	// Upload routes (Protected + Admin / Superadmin / Active Organizer)
	api.Post("/uploads/event-photo", middleware.Protected, middleware.AdminOrOrganizer, controllers.UploadEventPhoto)
	api.Post("/uploads/organizer-photo", middleware.Protected, middleware.AdminOrOrganizer, controllers.UploadOrganizerPhoto)
	api.Post("/uploads/band-photo", middleware.Protected, middleware.AdminOrOrganizer, controllers.UploadBandPhoto)
	api.Post("/uploads/singer-photo", middleware.Protected, middleware.AdminOrOrganizer, controllers.UploadSingerPhoto)

	// Order routes (Protected, customer only)
	api.Get("/orders", middleware.Protected, controllers.GetMyOrders)
	api.Get("/orders/:id", middleware.Protected, controllers.GetMyOrderByID)
	api.Get("/orders/:id/tickets", middleware.Protected, controllers.GetMyOrderTickets)
	api.Post("/orders", middleware.Protected, controllers.CreateOrder)
	api.Post("/orders/:id/pay", middleware.Protected, controllers.CreateOrderPayment)
	api.Post("/orders/:id/sync-payment", middleware.Protected, controllers.SyncOrderPayment)

	// Midtrans Webhook route (Public, diverifikasi menggunakan signature_key)
	api.Post("/payments/midtrans/notification", controllers.HandleMidtransNotification)

	// Customer Ticket routes (Protected, customer only)
	api.Get("/tickets/:identifier", middleware.Protected, controllers.GetMyTicketDetail)

	// Organizer Offline Order routes (Protected + AdminOrOrganizer)
	api.Get("/organizer/orders", middleware.Protected, middleware.AdminOrOrganizer, controllers.GetOrganizerOfflineOrders)
	api.Get("/organizer/orders/:id", middleware.Protected, middleware.AdminOrOrganizer, controllers.GetOrganizerOfflineOrderByID)
	api.Post("/organizer/orders", middleware.Protected, middleware.AdminOrOrganizer, controllers.CreateOfflineOrder)
	api.Post("/organizer/orders/:id/confirm-payment", middleware.Protected, middleware.AdminOrOrganizer, controllers.ConfirmOfflineOrderPayment)

	// Organizer Ticket Check-in routes (Protected + AdminOrOrganizer)
	api.Post("/organizer/tickets/check-in", middleware.Protected, middleware.AdminOrOrganizer, controllers.CheckInTicket)
}
